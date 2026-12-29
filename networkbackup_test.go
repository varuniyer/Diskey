package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varuniyer/diskey/store"
)

func backupOfServer(t *testing.T, address string) (to string) {
	t.Helper()
	to = filepath.Join(t.TempDir(), "backup")
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	summary, err := backupFrom(ctx, address, backupPassword, "", to)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := store.Verify(to)
	expectEqual(t, err, nil)
	expectEqual(t, verified, summary)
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
	for _, trimmed := range []bool{false, true} {
		t.Run(fmt.Sprintf("trimmed log %v", trimmed), func(t *testing.T) {
			opened, err := store.Open(t.TempDir(), store.Options{CacheBytes: 1 << 20, CheckpointBytes: 1 << 30})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { opened.Close() })
			runningServer, address := serveStore(t, opened, nil, keepLimits)
			admitBackups(t, runningServer)
			client := newProject(t, address, nil, "one")
			large := make([]byte, 100_000)
			rand.Read(large)
			values := map[string][]byte{"small": []byte("value"), "large": large}
			for key, value := range values {
				client.must(t, statusOK, putRequest(key, string(value)))
			}
			if trimmed {
				if err := opened.Checkpoint(); err != nil {
					t.Fatal(err)
				}
				values["after"] = []byte("the checkpoint")
				client.must(t, statusOK, putRequest("after", "the checkpoint"))
			}
			read, err := opened.ReadLog(0, 0, nil, 1<<20)
			expectEqual(t, err, nil)
			expectEqual(t, read.State == store.LogTrimmed, trimmed)
			expectValues(t, backupOfServer(t, address), values)
		})
	}
}

func TestANetworkBackupEndsWhileWritesGoOn(t *testing.T) {
	_, address := startBackupServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("before", "the backup"))
	writer := login(t, address, nil, "one", "one password")
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				writer.call(putRequest(fmt.Sprint("during ", i), "x"))
			}
		}
	}()
	defer func() { close(stop); <-stopped }()
	expectValues(t, backupOfServer(t, address), map[string][]byte{"before": []byte("the backup")})
}

func TestAFailedNetworkBackupLeavesNoFiles(t *testing.T) {
	_, address := startBackupServer(t, nil, keepLimits)
	directory := t.TempDir()
	to := filepath.Join(directory, "backup")
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := backupFrom(context.Background(), address, "a wrong password", "", to); err == nil {
		t.Fatal("a wrong password made a backup")
	}
	for name, entries := range map[string]int{directory: 1, to: 0} {
		held, err := os.ReadDir(name)
		expectEqual(t, err, nil)
		expectEqual(t, len(held), entries)
	}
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

// backupReplies sends a backup request and returns the replies through the one that ends the backup.
func backupReplies(t *testing.T, client *testClient) (replies [][]byte) {
	t.Helper()
	if err := client.send([]byte{operationBackup}); err != nil {
		t.Fatal(err)
	}
	for {
		reply, err := client.receive()
		if err != nil || len(reply) < 2 || reply[0] != statusOK {
			t.Fatalf("reply %d of a backup is %q, %v", len(replies), reply, err)
		}
		if replies = append(replies, bytes.Clone(reply)); reply[1] == partEnd {
			return replies
		}
	}
}

// TestTheServerSendsABackup rebuilds a store from the replies to a backup request and requires it to verify.
func TestTheServerSendsABackup(t *testing.T) {
	_, address := startBackupServer(t, nil, keepLimits)
	newProject(t, address, nil, "one").must(t, statusOK, putRequest("a", "1"))
	to := t.TempDir()
	backup, err := store.NewBackup(to)
	expectEqual(t, err, nil)
	replies := backupReplies(t, login(t, address, nil, backupName, backupPassword))
	for i := 0; replies[i][1] == partFile; {
		kind, number, content := replies[i][2], binary.BigEndian.Uint64(replies[i][3:]), []byte{}
		for i++; replies[i][1] == partData; i++ {
			content = append(content, replies[i][2:]...)
		}
		expectEqual(t, backup.Add(kind, number, bytes.NewReader(content)), nil)
	}
	_, err = backup.Finish()
	expectEqual(t, err, nil)
}
