package main

import (
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/varuniyer/Diskey/store"
)

func countKeys(t *testing.T, runningServer *server) (count int) {
	t.Helper()
	if err := runningServer.store.View(func(reader store.Reader) error { count = reader.Count(nil); return nil }); err != nil {
		t.Fatal(err)
	}
	return count
}

// TestTheServerDeletesExpiredKeysWithoutAWrite starts a server on a store with more expired keys than one commit deletes,
// one key that expires soon, and one that stays. The server must delete the expired ones by its timer.
func TestTheServerDeletesExpiredKeysWithoutAWrite(t *testing.T) {
	opened, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	const expiredKeys = 2*deletedKeysPerCommit + 1
	soon := time.Now().Add(700 * time.Millisecond)
	if err := opened.Update(func(transaction *store.Transaction) error {
		for i := range expiredKeys {
			transaction.PutWithExpiry(fmt.Appendf(nil, "expired/%d", i), nil, uint64(1+i))
		}
		transaction.PutWithExpiry([]byte("soon"), nil, uint64(soon.UnixMilli()))
		transaction.PutWithExpiry([]byte("stays"), nil, math.MaxInt64)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	runningServer, _ := serveStore(t, opened, nil, keepLimits)
	for deadline := time.Now().Add(20 * time.Second); countKeys(t, runningServer) > 1; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the store still holds %d keys", countKeys(t, runningServer))
		}
	}
	if early := time.Until(soon); early > 0 {
		t.Errorf("the last key left %v before its expiry", early)
	}
	if count := runningServer.metrics.expiredKeys.Load(); count != expiredKeys+1 {
		t.Errorf("the metric counts %d expired keys of %d", count, expiredKeys+1)
	}
	if err := opened.View(func(reader store.Reader) error {
		// Three commits delete the expired keys and one the last key, and each takes one sequence number.
		if !reader.Exists([]byte("stays")) || reader.CommittedSequence() != 5 {
			t.Errorf("the store is at the sequence number %d, and holds the key that stays as %v", reader.CommittedSequence(), reader.Exists([]byte("stays")))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAFailedCommitLeavesItsExpiredKeys fails the commit that would delete an expired key, and requires the key to stay
// until the server tries again at the end of its pause.
func TestAFailedCommitLeavesItsExpiredKeys(t *testing.T) {
	var ahead atomic.Int64
	var failing atomic.Bool
	start := time.Now()
	runningServer, address := startServer(t, nil, func(serverLimits *limits) {
		serverLimits.failCommit = failing.Load
		serverLimits.clock = func() time.Time { return start.Add(time.Duration(ahead.Load())) }
	})
	client := newProject(t, address, nil, "one")
	before := countKeys(t, runningServer)
	if err := runningServer.store.Update(func(transaction *store.Transaction) error {
		transaction.PutWithExpiry([]byte("k"), nil, uint64(start.UnixMilli()+1000))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failing.Store(true)
	ahead.Store(int64(2 * time.Second))
	client.must(t, statusFailed, putRequest("a", "v"))
	failing.Store(false)
	client.must(t, statusOK, putRequest("a", "v"))
	if count := countKeys(t, runningServer); count != before+2 {
		t.Errorf("the store holds %d keys during the pause and should hold %d", count, before+2)
	}
	ahead.Add(int64(expiryRetry))
	client.must(t, statusOK, putRequest("b", "v"))
	if count := countKeys(t, runningServer); count != before+2 {
		t.Errorf("the store holds %d keys after the pause and should hold %d", count, before+2)
	}
}

// TestATTLFollowsTheServersClock advances the clock of a server around the end of two TTLs. A get reads the remaining
// milliseconds plus 1, so an expired key that no commit has deleted yet reads as 1.
func TestATTLFollowsTheServersClock(t *testing.T) {
	var ahead atomic.Int64
	_, address := startServer(t, nil, func(serverLimits *limits) {
		// The clock starts half a millisecond after a whole one, which the server rounds up.
		serverLimits.clock = func() time.Time {
			return time.UnixMilli(1_800_000_000_000).Add(500*time.Microsecond + time.Duration(ahead.Load()))
		}
	})
	client := newProject(t, address, nil, "one")
	putWithTTL := func(key, value string, milliseconds uint64) {
		t.Helper()
		client.must(t, statusOK, transactionRequest(nil, []effect{{operation: effectPutWithTTL, key: []byte(key), value: []byte(value), ttlMilliseconds: milliseconds}}))
	}
	requireRemaining := func(key, value string, remaining uint64) {
		t.Helper()
		version := uint64(0)
		for _, flags := range []byte{flagRemainingTTL, flagKeysOnly | flagRemainingTTL, flagRemainingTTL} {
			// The third get names the key's version, so its reply holds no value.
			hasValue := flags == flagRemainingTTL && version == 0
			frameFields := client.must(t, statusOK, encodeRequest(request{operation: operationGet, key: []byte(key), flags: flags, version: version}))
			if frameFields.byte() != 1 {
				t.Fatalf("%s is absent", key)
			}
			version = frameFields.uint64()
			if (frameFields.byte() == 1) != hasValue || hasValue && string(frameFields.bytes()) != value {
				t.Fatalf("the get of %s with the flags %d holds another value than %q", key, flags, value)
			}
			if reported := frameFields.uint64(); reported != remaining || !frameFields.whole || len(frameFields.rest) != 0 {
				t.Fatalf("the get of %s with the flags %d reads the remaining time to live %d in place of %d", key, flags, reported, remaining)
			}
		}
	}
	putWithTTL("counter", "5", 60_000)
	putWithTTL("replaced", "v", 60_000)
	client.must(t, statusOK, transactionRequest(nil, []effect{{operation: effectAdd, key: []byte("counter"), amount: 2}}))
	client.must(t, statusOK, putRequest("replaced", "stays"))
	requireRemaining("counter", "7", 60_001)
	requireRemaining("replaced", "stays", 0)
	ahead.Store(int64(60*time.Second + 400*time.Microsecond))
	client.must(t, statusOK, putRequest("other", ""))
	requireRemaining("counter", "7", 1)
	ahead.Add(int64(100 * time.Microsecond))
	requireRemaining("counter", "7", 1)
	client.must(t, statusOK, transactionRequest([]condition{{key: []byte("counter"), absent: true}}, nil))
	if _, _, found := client.get(t, "counter"); found {
		t.Error("the counter outlived its TTL")
	}
	requireRemaining("replaced", "stays", 0)
}
