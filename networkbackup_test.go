package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/varuniyer/Diskey/store"
)

const backupPassword = "the backup password"

// startBackupServer serves a new store, over TLS when encryption is set, that admits network backups.
func startBackupServer(t *testing.T, encryption *tls.Config, adjust func(*limits)) (runningServer *server, address string) {
	t.Helper()
	runningServer, address = startServer(t, encryption, adjust)
	admitBackups(t, runningServer)
	return runningServer, address
}

func admitBackups(t *testing.T, runningServer *server) {
	t.Helper()
	hash, err := hashPassword(backupPassword)
	if err != nil {
		t.Fatal(err)
	}
	check, err := readPasswordHash(hash)
	if err != nil {
		t.Fatal(err)
	}
	if err := runningServer.admitBackup(check, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}); err != nil {
		t.Fatal(err)
	}
}

// newBackupRequest asks for a new backup: its ID is empty, and it starts at the first byte.
var newBackupRequest = []byte{operationBackup, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}

// backupReplies asks for a new backup and returns the replies through the one with its last byte.
func backupReplies(t *testing.T, client *testClient) (replies [][]byte) {
	t.Helper()
	if err := client.send(newBackupRequest); err != nil {
		t.Fatal(err)
	}
	var size, read uint64
	for read == 0 || read < size {
		reply, err := client.receive()
		if err != nil || len(reply) < 2 || reply[0] != statusOK {
			t.Fatalf("reply %d of a backup is %q, %v", len(replies), reply, err)
		}
		replies = append(replies, bytes.Clone(reply))
		switch reply[1] {
		case partFile:
			size += binary.BigEndian.Uint64(reply[11:])
		case partData:
			read += uint64(len(reply) - 2)
		}
	}
	return replies
}

// emptyDirectory returns a new directory to back up into.
func emptyDirectory(t *testing.T) string {
	t.Helper()
	to := filepath.Join(t.TempDir(), "backup")
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	return to
}

// expectNoFiles requires a failed backup to leave its directory empty and nothing beside it.
func expectNoFiles(t *testing.T, to string) {
	t.Helper()
	for directory, entries := range map[string]int{filepath.Dir(to): 1, to: 0} {
		held, err := os.ReadDir(directory)
		expectEqual(t, err, nil)
		expectEqual(t, len(held), entries)
	}
}

func backupOfServer(t *testing.T, address string) (to string) {
	t.Helper()
	to, err := backUp(t, address)
	if err != nil {
		t.Fatal(err)
	}
	beside, err := os.ReadDir(filepath.Dir(to))
	expectEqual(t, err, nil)
	expectEqual(t, len(beside), 1)
	return to
}

func expectValues(t *testing.T, directory string, values map[string][]byte) {
	t.Helper()
	opened, err := store.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	expectEqual(t, opened.View(func(reader store.Reader) error {
		for key, value := range values {
			// A project's keys hold its name and a zero byte before them.
			held, _, found, err := reader.Get(append(projectPrefix("one"), key...))
			if err != nil {
				return err
			}
			if !found || !bytes.Equal(held, value) {
				t.Errorf("the backup holds %d bytes for %s, found %v, and the server holds %d", len(held), key, found, len(value))
			}
		}
		return nil
	}), nil)
}

func TestANetworkBackupHoldsTheServersKeys(t *testing.T) {
	for _, checkpointed := range []bool{false, true} {
		t.Run(fmt.Sprintf("after a checkpoint %v", checkpointed), func(t *testing.T) {
			opened, err := store.Open(t.TempDir(), store.Options{CacheBytes: 1 << 20, CheckpointBytes: 1 << 30})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { opened.Close() })
			runningServer, address := serveStore(t, opened, nil, keepLimits)
			admitBackups(t, runningServer)
			client := newProject(t, address, nil, "one")
			large := make([]byte, 3<<20)
			rand.Read(large)
			values := map[string][]byte{"small": []byte("value"), "large": large}
			for key, value := range values {
				client.must(t, statusOK, putRequest(key, string(value)))
			}
			if checkpointed {
				if err := opened.Checkpoint(); err != nil {
					t.Fatal(err)
				}
				values["after"] = []byte("the checkpoint")
				client.must(t, statusOK, putRequest("after", "the checkpoint"))
			}
			expectValues(t, backupOfServer(t, address), values)
		})
	}
}

// TestANetworkBackupUnderWritesHoldsAPrefix backs a server up while a writer commits and the store checkpoints. The
// writer's commit i puts the key i and writes i into "last", so a backup that holds a state of the server holds
// each key up to its "last", which is at or after the last commit that was acknowledged before the backup.
func TestANetworkBackupUnderWritesHoldsAPrefix(t *testing.T) {
	opened, err := store.Open(t.TempDir(), store.Options{CacheBytes: 1 << 16, CheckpointBytes: 1 << 16})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { opened.Close() })
	runningServer, address := serveStore(t, opened, nil, keepLimits)
	admitBackups(t, runningServer)
	newProject(t, address, nil, "one")
	writer := login(t, address, nil, "one", "one password")
	value := func(i int) string { return strings.Repeat(fmt.Sprintf("%06d", i), 1+i%7*i%11*40) }
	var acknowledged atomic.Int64
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			// Each round replaces the value of one key, so value files die while backups read them.
			requests := [][]byte{putRequest(fmt.Sprint("k", i), value(i)), putRequest("replaced", value(i)), putRequest("last", fmt.Sprint(i))}
			for _, request := range requests {
				if reply, err := writer.call(request); err != nil || reply[0] != statusOK {
					t.Errorf("a put answered %q, %v", reply, err)
					return
				}
			}
			acknowledged.Store(int64(i))
		}
	}()
	defer func() { close(stop); <-stopped }()
	for acknowledged.Load() < 50 {
		time.Sleep(time.Millisecond)
	}
	for range 8 {
		before := int(acknowledged.Load())
		to := backupOfServer(t, address)
		restored, err := store.Open(to)
		if err != nil {
			t.Fatal(err)
		}
		expectEqual(t, restored.View(func(reader store.Reader) error {
			get := func(key string) string {
				held, _, _, err := reader.Get(append(projectPrefix("one"), key...))
				expectEqual(t, err, nil)
				return string(held)
			}
			last, err := strconv.Atoi(get("last"))
			if err != nil || last < before {
				t.Fatalf("the backup ends at commit %d, %v, and %d were acknowledged before it", last, err, before)
			}
			for i := 1; i <= last; i++ {
				if held := get(fmt.Sprint("k", i)); held != value(i) {
					t.Fatalf("the backup ends at commit %d and holds %d bytes for the key of commit %d", last, len(held), i)
				}
			}
			return nil
		}), nil)
		expectEqual(t, restored.Close(), nil)
	}
}

// replayingServer answers a login and then writes reply to the next request and closes. It refuses the backup to
// each later connection.
func replayingServer(t *testing.T, reply []byte) (address string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			socket, err := listener.Accept()
			if err != nil {
				return
			}
			reader := bufio.NewReader(socket)
			if _, _, err := readFrame(reader, maxHelloBytes, nil); err == nil {
				socket.Write([]byte{0, 0, 0, 1, statusOK})
				if _, _, err := readFrame(reader, maxHelloBytes, nil); err == nil {
					socket.Write(reply)
				}
			}
			socket.Close()
			reply = appendBytes(nil, []byte{statusInvalid})
		}
	}()
	return listener.Addr().String()
}

// TestACutOrRefusedBackupLeavesNoFiles replays the replies of a backup up to each reply and into it, and then
// ends the connection or answers that the backup failed. Only the whole run of replies makes a backup.
func TestACutOrRefusedBackupLeavesNoFiles(t *testing.T) {
	opened, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { opened.Close() })
	runningServer, address := serveStore(t, opened, nil, keepLimits)
	admitBackups(t, runningServer)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("large", strings.Repeat("x", 100_000)))
	expectEqual(t, opened.Checkpoint(), nil)
	client.must(t, statusOK, putRequest("small", "v"))
	replies := backupReplies(t, login(t, address, nil, backupName, backupPassword))
	var stream []byte
	for i, reply := range replies {
		frame := appendBytes(nil, reply)
		for name, cut := range map[string][]byte{
			"before":         stream,
			"in its length":  append(slices.Clip(stream), frame[:2]...),
			"in its body":    append(slices.Clip(stream), frame[:len(frame)-1]...),
			"with a failure": appendBytes(slices.Clip(stream), append([]byte{statusFailed}, "a disk failed"...)),
		} {
			to := emptyDirectory(t)
			if _, err := backupFrom(context.Background(), replayingServer(t, cut), backupPassword, "", to); err == nil {
				t.Fatalf("a backup that ended %s reply %d of %d succeeded", name, i, len(replies))
			}
			expectNoFiles(t, to)
		}
		stream = append(stream, frame...)
	}
	held := func(kind byte, size uint64) []byte {
		reply := binary.BigEndian.AppendUint64([]byte{statusOK, partFile, kind}, 0)
		return binary.BigEndian.AppendUint64(reply, size)
	}
	for name, wrong := range map[string][][]byte{
		"data before the ID":      {{statusOK, partData, 1}},
		"an empty ID":             {{statusOK, partID}},
		"data without files":      {{statusOK, partID, 1}, {statusOK, partData, 1}},
		"a part of no type":       {replies[0], {statusOK, 0}},
		"a short file reply":      {{statusOK, partID, 1}, {statusOK, partFile, store.TreeFile}},
		"a file of no type":       {{statusOK, partID, 1}, held(9, 1), {statusOK, partData, 1}},
		"a file of negative size": {{statusOK, partID, 1}, held(store.SegmentFile, 1<<63), {statusOK, partData, 1}},
		"more data than files":    {{statusOK, partID, 1}, held(store.SegmentFile, 1), {statusOK, partData, 1, 2}},
		"a file twice":            {{statusOK, partID, 1}, held(store.SegmentFile, 1), held(store.SegmentFile, 1), {statusOK, partData, 1, 1}},
	} {
		var sent []byte
		for _, reply := range wrong {
			sent = appendBytes(sent, reply)
		}
		to := emptyDirectory(t)
		if _, err := backupFrom(context.Background(), replayingServer(t, sent), backupPassword, "", to); err == nil {
			t.Errorf("%s made a backup", name)
		}
		expectNoFiles(t, to)
	}
	to := emptyDirectory(t)
	summary, err := backupFrom(context.Background(), replayingServer(t, stream), backupPassword, "", to)
	expectEqual(t, err, nil)
	verified, err := store.Verify(to)
	expectEqual(t, err, nil)
	expectEqual(t, verified, summary)
}

// TestANetworkBackupOfDamagedFilesFails flips bytes of a served store's log, value file, and tree, and requires
// each backup to fail and leave no files.
func TestANetworkBackupOfDamagedFilesFails(t *testing.T) {
	for name, damage := range map[string]struct {
		pattern string
		offsets func(size int) []int
	}{
		"the log":      {"*.log", func(int) []int { return []int{13} }},
		"a value file": {"*.val", func(size int) []int { return []int{size / 2} }},
		"the tree's pages": {"data.btree", func(size int) (offsets []int) {
			for offset := 2*16<<10 + 20; offset < size; offset += 16 << 10 {
				offsets = append(offsets, offset)
			}
			return offsets
		}},
	} {
		t.Run(name, func(t *testing.T) {
			data := t.TempDir()
			opened, err := store.Open(data)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { opened.Close() })
			runningServer, address := serveStore(t, opened, nil, keepLimits)
			admitBackups(t, runningServer)
			client := newProject(t, address, nil, "one")
			large := make([]byte, 100_000)
			rand.Read(large)
			client.must(t, statusOK, putRequest("large", string(large)))
			expectEqual(t, opened.Checkpoint(), nil)
			client.must(t, statusOK, putRequest("first", "v"))
			client.must(t, statusOK, putRequest("second", "v"))
			files, err := filepath.Glob(filepath.Join(data, damage.pattern))
			if err != nil || len(files) != 1 {
				t.Fatalf("the files are %v, %v", files, err)
			}
			content, err := os.ReadFile(files[0])
			expectEqual(t, err, nil)
			for _, offset := range damage.offsets(len(content)) {
				content[offset] ^= 1
			}
			expectEqual(t, os.WriteFile(files[0], content, 0o600), nil)
			to := emptyDirectory(t)
			if _, err := backupFrom(context.Background(), address, backupPassword, "", to); err == nil {
				t.Fatal("a backup of the damaged store succeeded")
			}
			expectNoFiles(t, to)
		})
	}
}

// TestAStalledBackupEnds requires the server to end a backup whose client stops reading, which frees its slot.
func TestAStalledBackupEnds(t *testing.T) {
	runningServer, address := startBackupServer(t, nil, func(serverLimits *limits) { serverLimits.stallTimeout = 200 * time.Millisecond })
	client := newProject(t, address, nil, "one")
	large := make([]byte, 8<<20)
	for i := range 4 {
		rand.Read(large)
		client.must(t, statusOK, putRequest(fmt.Sprint("large", i), string(large)))
	}
	backupClient := login(t, address, nil, backupName, backupPassword)
	expectEqual(t, backupClient.send(newBackupRequest), nil)
	for _, running := range []int{1, 0} {
		for deadline := time.Now().Add(20 * time.Second); len(runningServer.backups) != running; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the server sends %d backups, and the test expects %d", len(runningServer.backups), running)
			}
		}
	}
}

func TestAFailedLoginLeavesNoFiles(t *testing.T) {
	_, address := startBackupServer(t, nil, keepLimits)
	to := emptyDirectory(t)
	if _, err := backupFrom(context.Background(), address, "a wrong password", "", to); err == nil {
		t.Fatal("a wrong password made a backup")
	}
	expectNoFiles(t, to)
}

func TestANetworkBackupLogsInOverTLSToTheCertificateItTrusts(t *testing.T) {
	directory := t.TempDir()
	serverTLS, clientTLS := newCertificate(t, directory)
	_, address := startBackupServer(t, serverTLS, keepLimits)
	newProject(t, address, clientTLS, "one").must(t, statusOK, putRequest("k", "v"))
	// A backup that trusts another certificate fails its login.
	otherDirectory := t.TempDir()
	newCertificate(t, otherDirectory)
	for certificateDirectory, trusted := range map[string]bool{directory: true, otherDirectory: false} {
		to := t.TempDir()
		_, err := backupFrom(context.Background(), address, backupPassword, filepath.Join(certificateDirectory, "certificate.pem"), filepath.Join(to, "."))
		if (err == nil) != trusted {
			t.Errorf("trusting the server's certificate %v: %v", trusted, err)
		}
	}
}

func TestThePasswordFileOfABackup(t *testing.T) {
	directory := t.TempDir()
	writeFile := func(name string, mode os.FileMode, content string) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(path, mode)
		return path
	}
	for name, ok := range map[string]struct {
		path string
		want string
		fail bool
	}{
		"a line":                 {writeFile("one", 0o600, "secret\n"), "secret", false},
		"a line with a line end": {writeFile("two", 0o400, "secret\r\nmore"), "secret", false},
		"no line end":            {writeFile("three", 0o600, "secret"), "secret", false},
		"group access":           {writeFile("four", 0o640, "secret\n"), "", true},
		"access for others":      {writeFile("five", 0o604, "secret\n"), "", true},
		"an empty file":          {writeFile("six", 0o600, ""), "", true},
		"an empty first line":    {writeFile("seven", 0o600, "\nsecret\n"), "", true},
		"a directory":            {directory, "", true},
		"a missing file":         {filepath.Join(directory, "missing"), "", true},
	} {
		got, err := readPasswordFile(ok.path)
		if (err != nil) != ok.fail || got != ok.want {
			t.Errorf("%s: the password is %q, %v", name, got, err)
		}
	}
}

func TestANetworkBackupUsesTLSBeyondTheLoopback(t *testing.T) {
	for address, wantTLS := range map[string]bool{"127.0.0.1:7001": false, "[::1]:7001": false, "192.0.2.1:7001": true, "server.example:7001": true} {
		encryption, err := encryptionFor(address, "")
		if err != nil || (encryption != nil) != wantTLS {
			t.Errorf("%s: TLS is %v, %v", address, encryption != nil, err)
		} else if wantTLS && encryption.ServerName != strings.Split(strings.Trim(address, "[]"), ":")[0] {
			t.Errorf("%s: the server name is %q", address, encryption.ServerName)
		}
	}
	directory := t.TempDir()
	newCertificate(t, directory)
	if encryption, err := encryptionFor("127.0.0.1:7001", filepath.Join(directory, "certificate.pem")); err != nil || encryption == nil || encryption.RootCAs == nil {
		t.Errorf("a certificate file at a loopback address: %v", err)
	}
	empty := filepath.Join(directory, "empty.pem")
	os.WriteFile(empty, nil, 0o600)
	if _, err := encryptionFor("127.0.0.1:7001", empty); err == nil {
		t.Error("a file without a certificate was accepted")
	}
	if _, err := encryptionFor("no port", ""); err == nil {
		t.Error("an address without a port was accepted")
	}
}
