package main

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/varuniyer/diskey/store"
)

// cuttingProxy forwards each connection to the server at target and ends it after the number of the server's bytes
// that cut returns for the connection's number, which counts from 1. A negative cut lets the connection run.
func cuttingProxy(t *testing.T, target func(connection int) string, cut func(connection int) int64) (address string, connections *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	connections = new(atomic.Int32)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			number := int(connections.Add(1))
			go func() {
				defer client.Close()
				server, err := net.Dial("tcp", target(number))
				if err != nil {
					return
				}
				defer server.Close()
				go io.Copy(server, client)
				if most := cut(number); most >= 0 {
					io.CopyN(client, server, most)
				} else {
					io.Copy(client, server)
				}
			}()
		}
	}()
	return listener.Addr().String(), connections
}

// checkpointedStore returns a store that holds large values in a checkpoint and in the log after it, with a server
// whose data replies are small, and the values.
func checkpointedStore(t *testing.T, directory string) (opened *store.Store, address string, client *testClient, values map[string][]byte) {
	t.Helper()
	opened, err := store.Open(directory, store.Options{CacheBytes: 1 << 20, CheckpointBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { opened.Close() })
	runningServer, address := serveStore(t, opened, nil, func(limits *limits) { limits.backupChunkBytes = 3000 })
	admitBackups(t, runningServer)
	client = newProject(t, address, nil, "one")
	values = map[string][]byte{}
	for i := range 12 {
		if i == 8 {
			expectEqual(t, opened.Checkpoint(), nil)
		}
		key, value := fmt.Sprint("large", i), strings.Repeat(string(rune('a'+i)), 20_000)
		client.must(t, statusOK, putRequest(key, value))
		values[key] = []byte(value)
	}
	return opened, address, client, values
}

// backUp backs up the server at address into a new directory, which a failure leaves empty.
func backUp(t *testing.T, address string) (to string, err error) {
	t.Helper()
	to = emptyDirectory(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	summary, err := backupFrom(ctx, address, backupPassword, "", to)
	if err != nil {
		expectNoFiles(t, to)
		return to, err
	}
	verified, err := store.Verify(to)
	expectEqual(t, err, nil)
	expectEqual(t, verified, summary)
	return to, nil
}

// TestABrokenNetworkBackupResumes ends a backup's first connection after each of many counts of bytes, and then
// ends every connection of another backup after a random count, while a writer commits.
func TestABrokenNetworkBackupResumes(t *testing.T) {
	_, address, client, values := checkpointedStore(t, t.TempDir())
	var stop atomic.Bool
	var writer sync.WaitGroup
	writer.Go(func() {
		for i := 0; !stop.Load(); i++ {
			client.must(t, statusOK, putRequest(fmt.Sprint("written", i%8), strings.Repeat("w", 1000)))
			time.Sleep(time.Millisecond)
		}
	})
	defer func() { stop.Store(true); writer.Wait() }()
	target := func(int) string { return address }
	// The login's reply, the ID, and the files' replies and the first data reply fit in the first 3500 bytes.
	for first := int64(3_500); first < 260_000; first += 3_989 {
		proxy, connections := cuttingProxy(t, target, func(connection int) int64 {
			if connection == 1 {
				return first
			}
			return -1
		})
		to, err := backUp(t, proxy)
		if err != nil {
			t.Fatalf("a backup whose connection ended after %d bytes: %v", first, err)
		}
		expectValues(t, to, values)
		if connections.Load() != 2 {
			t.Fatalf("a backup whose connection ended after %d bytes took %d connections", first, connections.Load())
		}
	}
	for range 4 {
		proxy, connections := cuttingProxy(t, target, func(int) int64 { return 4_000 + rand.Int64N(40_000) })
		to, err := backUp(t, proxy)
		if err != nil {
			t.Fatal(err)
		}
		expectValues(t, to, values)
		if connections.Load() < 4 {
			t.Fatalf("the backup took %d connections", connections.Load())
		}
	}
	// A reconnection that ends before the backup's data is tried again.
	proxy, connections := cuttingProxy(t, target, func(connection int) int64 {
		return []int64{50_000, 3, -1}[connection-1]
	})
	to, err := backUp(t, proxy)
	expectEqual(t, err, nil)
	expectValues(t, to, values)
	expectEqual(t, connections.Load(), int32(3))
}

func TestANetworkBackupDoesNotResumeAfterACheckpoint(t *testing.T) {
	opened, address, client, _ := checkpointedStore(t, t.TempDir())
	proxy, connections := cuttingProxy(t, func(connection int) string {
		if connection == 2 {
			client.must(t, statusOK, putRequest("after", "v"))
			expectEqual(t, opened.Checkpoint(), nil)
		}
		return address
	}, func(int) int64 { return 50_000 })
	if _, err := backUp(t, proxy); err == nil || !strings.Contains(err.Error(), "checkpointed") {
		t.Errorf("a backup that a checkpoint followed returned %v", err)
	}
	expectEqual(t, connections.Load(), int32(2))
}

func TestANetworkBackupResumesAfterTheServerRestarts(t *testing.T) {
	directory := t.TempDir()
	opened, address, _, values := checkpointedStore(t, directory)
	proxy, connections := cuttingProxy(t, func(connection int) string {
		if connection == 2 {
			// The server is away, and the client tries again.
			expectEqual(t, opened.Close(), nil)
			return "127.0.0.1:1"
		}
		if connection == 3 {
			reopened, err := store.Open(directory)
			if err != nil {
				t.Error(err)
				return address
			}
			t.Cleanup(func() { reopened.Close() })
			runningServer, restarted := serveStore(t, reopened, nil, keepLimits)
			admitBackups(t, runningServer)
			address = restarted
		}
		return address
	}, func(connection int) int64 {
		if connection == 1 {
			return 100_000
		}
		return -1
	})
	to, err := backUp(t, proxy)
	expectEqual(t, err, nil)
	expectValues(t, to, values)
	expectEqual(t, connections.Load(), int32(3))
}

// TestACanceledNetworkBackupStopsReconnecting cancels a backup whose server stays away.
func TestACanceledNetworkBackupStopsReconnecting(t *testing.T) {
	_, address, _, _ := checkpointedStore(t, t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	proxy, _ := cuttingProxy(t, func(connection int) string {
		if connection > 1 {
			cancel()
			return "127.0.0.1:1"
		}
		return address
	}, func(int) int64 { return 50_000 })
	to := emptyDirectory(t)
	if _, err := backupFrom(ctx, proxy, backupPassword, "", to); err == nil {
		t.Error("a canceled backup succeeded")
	}
	expectNoFiles(t, to)
}
