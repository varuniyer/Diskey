package store

import (
	"bytes"
	"maps"
	"math/rand/v2"
	"testing"
)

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
