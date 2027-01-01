package store

import (
	"bytes"
	"maps"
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
			if err := store.Checkpoint(); err != nil {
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
