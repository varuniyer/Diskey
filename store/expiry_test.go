package store

import (
	"bytes"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"testing"
)

// TestAKeysExpiryFollowsItsWrites writes a key with PutWithExpiry, Add, Put, and Delete, with the key's last change in
// the same commit, in memory, and in the tree, and reads the expiry back before and after a restart.
func TestAKeysExpiryFollowsItsWrites(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("k")
	expect := func(why, value string) {
		t.Helper()
		found, err := contents(store)
		if err != nil || found["k"] != value {
			t.Errorf("%s: the store holds %q, %v and should hold %q", why, found["k"], err, value)
		}
	}
	update := func(write func(*Transaction)) {
		t.Helper()
		if err := store.Update(func(transaction *Transaction) error { write(transaction); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	add := func(transaction *Transaction) {
		if _, err := transaction.Add(key, 2); err != nil {
			t.Error(err)
		}
	}
	for _, checkpointed := range []bool{false, true} {
		settle := func() {
			if checkpointed {
				if err := store.Checkpoint(); err != nil {
					t.Fatal(err)
				}
			}
		}
		update(func(transaction *Transaction) { transaction.PutWithExpiry(key, []byte("1"), 70) })
		settle()
		expect("a put with an expiry", expiring("1", 70))
		update(add)
		settle()
		expect("an add", expiring("3", 70))
		update(func(transaction *Transaction) { transaction.PutWithExpiry(key, []byte("4"), 60); add(transaction) })
		settle()
		expect("an add after a put of its commit", expiring("6", 60))
		reopened, err := openOn(memory, "d")
		if err != nil {
			t.Fatal(err)
		}
		store = reopened
		expect("a restart", expiring("6", 60))
		update(func(transaction *Transaction) { transaction.Put(key, []byte("7")) })
		settle()
		expect("a put without an expiry", "7")
		update(func(transaction *Transaction) { transaction.Delete(key) })
		settle()
		expect("a delete", "")
	}
}

// TestExpireDeletesAtMostItsLimitAndReachesEveryExpiredKey advances a clock over random puts, deletes, checkpoints, and
// reopens. It runs Expire in commits of a few entries until none at or before the clock is left, and then compares the
// store with a map.
func TestExpireDeletesAtMostItsLimitAndReachesEveryExpiredKey(t *testing.T) {
	expired := 0
	for seed := range uint64(40) {
		random := rand.New(rand.NewPCG(seed, 3))
		memory := newMemoryFileSystem(nil)
		options := Options{CacheBytes: 1 << 20, CheckpointBytes: 1 << (9 + random.IntN(8))}
		store, err := openOn(memory, "d", options)
		if err != nil {
			t.Fatal(err)
		}
		model, now := map[string]string{}, uint64(1)
		for round := range 60 {
			workloadStep := step{name: "commit"}
			for range random.IntN(30) {
				changed := change{key: fmt.Sprint("key", random.IntN(200)), value: bytes.Repeat([]byte("v"), random.IntN(40))}
				switch random.IntN(5) {
				case 0:
					changed = change{key: changed.key, isDelete: true}
				case 1:
				default:
					// A few expiries have passed already, and sort before entries that earlier commits read.
					changed.expiry, changed.hasExpiry = now+uint64(random.IntN(200))-min(now, 20), true
				}
				workloadStep.changes = append(workloadStep.changes, changed)
			}
			switch random.IntN(6) {
			case 0:
				workloadStep.name = "checkpoint"
			case 1:
				workloadStep.name = "reopen"
			case 2:
				if err = store.CheckpointIfDue(); err != nil {
					t.Fatal(err)
				}
			}
			if store, err = runStep(store, memory, workloadStep, options); err != nil {
				t.Fatal(err)
			}
			if workloadStep.name == "commit" {
				applyStep(model, workloadStep)
			}
			now += uint64(random.IntN(30))
			limit := 1 + random.IntN(6)
			for {
				next, found, err := store.NextExpiry()
				if err != nil {
					t.Fatal(err)
				}
				if !found || next > now {
					break
				}
				before, err := contents(store)
				if err != nil {
					t.Fatal(err)
				}
				deleted := 0
				if err = store.Update(func(transaction *Transaction) (err error) {
					deleted, err = transaction.Expire(now, limit)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				after, err := contents(store)
				if err != nil || deleted > limit || len(before)-len(after) != deleted {
					t.Fatalf("seed %d, round %d: Expire with the limit %d states %d deletes, and the store went from %d keys to %d, %v", seed, round, limit, deleted, len(before), len(after), err)
				}
				expired += deleted
			}
			applyStep(model, step{now: now, hasNow: true})
			if found, err := contents(store); err != nil || !maps.Equal(found, model) {
				t.Fatalf("seed %d, round %d, clock %d: the store holds %s, %v, and the model %s", seed, round, now, short(found), err, short(model))
			}
		}
	}
	t.Logf("%d keys expired.", expired)
}

// TestExpireTakesTheGreatestClockAndANegativeLimit gives Expire the greatest clock with a negative, a zero, and a
// positive limit.
func TestExpireTakesTheGreatestClockAndANegativeLimit(t *testing.T) {
	store, err := openOn(newMemoryFileSystem(nil), "d")
	if err != nil {
		t.Fatal(err)
	}
	if err = commitStep(store, step{changes: []change{{key: "k", value: []byte("v"), expiry: math.MaxUint64, hasExpiry: true}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(transaction *Transaction) error {
		for _, expected := range []struct{ limit, deleted int }{{-1, 0}, {0, 0}, {1, 1}} {
			if deleted, err := transaction.Expire(math.MaxUint64, expected.limit); err != nil || deleted != expected.deleted {
				t.Errorf("Expire with the limit %d deleted %d keys, %v, and should delete %d", expected.limit, deleted, err, expected.deleted)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, store, "k")
}

// TestExpireChangesARangeThatHeldTheKey requires that an expiry refuse a range condition from before it, and that a
// snapshot from before it keep the key.
func TestExpireChangesARangeThatHeldTheKey(t *testing.T) {
	store, err := openOn(newMemoryFileSystem(nil), "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := commitStep(store, step{changes: []change{{key: "a/1", value: []byte("v"), expiry: 5, hasExpiry: true}}}); err != nil {
		t.Fatal(err)
	}
	held := store.Hold()
	defer held.Release()
	requireRange(t, store, "a/", "a0", 1, true, "before the expiry")
	if err := commitStep(store, step{now: 4, hasNow: true}); err != nil || store.sequence != 1 {
		t.Fatalf("a clock before the expiry left the sequence number %d, %v", store.sequence, err)
	}
	if err := commitStep(store, step{now: 5, hasNow: true}); err != nil {
		t.Fatal(err)
	}
	requireRange(t, store, "a/", "a0", 1, false, "after the expiry")
	requireAbsent(t, store, "a/1")
	if err := held.View(func(reader Reader) error {
		if !reader.Exists([]byte("a/1")) {
			t.Error("the snapshot from before the expiry lacks the key")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestOpenUpgradesAStoreWithoutExpiries opens a store of the format without expiries, from each state that a
// power cut during the upgrade leaves, and takes a backup of one before its upgrade.
func TestOpenUpgradesAStoreWithoutExpiries(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c"} {
		put(t, store, key, compressible(900))
		if key != "c" {
			if err = store.Checkpoint(); err != nil {
				t.Fatal(err)
			}
		}
	}
	want, err := contents(store)
	if err != nil {
		t.Fatal(err)
	}
	withoutExpiries := memory.volatile()
	withoutExpiries[treeName] = bytes.Clone(withoutExpiries[treeName])
	for slot := range uint32(2) {
		at := int(slot) * pageBytes
		// A root without expiries is the magic GLB3 and 38 more bytes.
		copy(withoutExpiries[treeName][at:], encodePage(slot, pageLink{}, append([]byte("GLB3"), withoutExpiries[treeName][at+pageHeaderBytes+4:][:38]...)))
	}
	copied := newMemoryFileSystem(nil)
	if _, err := backupOn(newMemoryFileSystem(withoutExpiries), copied, "d", "b"); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(copied.volatile()[treeName][store.root.Generation%2*uint64(pageBytes)+pageHeaderBytes:], []byte("GLB3")) {
		t.Error("the backup of a store without expiries has a root of another format")
	}
	upgrading := newMemoryFileSystem(withoutExpiries)
	if _, err := openOn(upgrading, "d"); err != nil {
		t.Fatal(err)
	}
	states := []map[string][]byte{withoutExpiries, copied.volatile()}
	for operations := range upgrading.operationCount() + 1 {
		upgrading.powerCutBaseAfter(operations).states(rand.New(rand.NewPCG(uint64(operations), 1)), 1000, func(files map[string][]byte, _ string) { states = append(states, files) })
	}
	for _, files := range states {
		memory := newMemoryFileSystem(files)
		upgraded, err := openOn(memory, "d")
		if err != nil {
			t.Fatal(err)
		}
		if upgraded.root.Magic != rootMagic {
			t.Errorf("the open store has the root format %s", upgraded.root.Magic)
		}
		if err := commitStep(upgraded, step{changes: []change{{key: "d", value: []byte("v"), expiry: 5, hasExpiry: true}}}); err != nil {
			t.Fatal(err)
		}
		if err := upgraded.Checkpoint(); err != nil {
			t.Fatal(err)
		}
		if _, err := verifyOn(newMemoryFileSystem(memory.volatile()), "d", treeName); err != nil {
			t.Fatal(err)
		}
		with := maps.Clone(want)
		with["d"] = expiring("v", 5)
		if found, err := contents(upgraded); err != nil || !maps.Equal(found, with) {
			t.Fatalf("the upgraded store holds %s, %v and should hold %s", short(found), err, short(with))
		}
	}
	t.Logf("%d states opened.", len(states))
}
