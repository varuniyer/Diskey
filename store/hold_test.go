package store

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
)

// TestAHeldSnapshotOutlastsCheckpoints overwrites and deletes a held state's keys across several checkpoints, which
// rewrite the tree's pages and value files, and reads the held state again.
func TestAHeldSnapshotOutlastsCheckpoints(t *testing.T) {
	store, err := Open(t.TempDir(), Options{CacheBytes: 0, CheckpointBytes: 64 << 10, LogRetainBytes: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := func(i int) []byte { return fmt.Appendf(nil, "key%04d", i) }
	value := func(round, i int) []byte {
		// Every tenth value is long enough for a value file.
		length := 100
		if i%10 == 0 {
			length = 20_000
		}
		return bytes.Repeat([]byte{byte(round + i)}, length)
	}
	write := func(round int) {
		for i := range 500 {
			if err := store.Update(func(transaction *Transaction) error {
				if round > 1 && i%3 == 0 {
					transaction.Delete(key(i))
				} else {
					transaction.Put(key(i), value(round, i))
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.CheckpointIfDue(); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(1)
	held := store.Hold()
	sequence := store.sequence
	for round := 2; round < 6; round++ {
		write(round)
	}
	if err := held.View(func(reader Reader) error {
		if reader.CommittedSequence() != sequence || reader.Count(nil) != 500 {
			t.Errorf("the held state has the sequence %d and %d keys", reader.CommittedSequence(), reader.Count(nil))
		}
		for i := range 500 {
			read, _, found, err := reader.Get(key(i))
			if err != nil || !found || !bytes.Equal(read, value(1, i)) {
				return fmt.Errorf("key %d reads as %d bytes, %v, %v", i, len(read), found, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	held.Release()
	held.Release()
	if err := held.View(func(Reader) error { return nil }); !errors.Is(err, ErrSnapshotEnded) {
		t.Fatalf("a view after the release returns %v", err)
	}
	if len(store.pinned) != 0 {
		t.Fatalf("the release leaves the pins %v", store.pinned)
	}
}
