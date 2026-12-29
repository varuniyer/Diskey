package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/varuniyer/diskey/store"
)

func backupOfPrimary(t *testing.T, address string) (to string) {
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
			expectValues(t, backupOfPrimary(t, address), values)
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
	expectValues(t, backupOfPrimary(t, address), map[string][]byte{"before": []byte("the backup")})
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
