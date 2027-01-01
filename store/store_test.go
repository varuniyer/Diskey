package store

import (
	"bytes"
	"encoding/binary"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// twoRecords returns a log of two commits, each with its marker, and the offset where the second
// commit's record starts.
func twoRecords() (log []byte, second int) {
	first := encodeRecord(1, []change{{key: "a", value: []byte("one"), version: 1}, {key: "b", value: []byte("two"), version: 1}}, 0)
	chainedChecksum := binary.BigEndian.Uint32(first[8:])
	log = append(first, encodeMarker(chainedChecksum)...)
	record := encodeRecord(2, []change{{key: "a", isDelete: true}, {key: "c", value: []byte("three"), version: 2}}, chainedChecksum)
	return append(append(log, record...), encodeMarker(binary.BigEndian.Uint32(record[8:]))...), len(log)
}

// openLog opens a store on a directory whose one segment holds the given bytes, and returns the
// segment's path.
func openLog(t *testing.T, log []byte) (*Store, string, error) {
	directory := t.TempDir()
	for name, data := range withLog(log) {
		if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := Open(directory)
	return store, filepath.Join(directory, "00000000.log"), err
}

func requireGet(t *testing.T, store *Store, key, value string, version uint64) {
	t.Helper()
	store.View(func(reader Reader) error {
		got, gotVersion, found, err := reader.Get([]byte(key))
		if err != nil || !found || string(got) != value || gotVersion != version {
			t.Errorf("get(%q) = %q, version %d, found %v, error %v", key, got, gotVersion, found, err)
		}
		return nil
	})
}

func requireAbsent(t *testing.T, store *Store, key string) {
	t.Helper()
	store.View(func(reader Reader) error {
		if got, _, found, err := reader.Get([]byte(key)); err != nil || found {
			t.Errorf("get(%q) = %q, found %v, error %v", key, got, found, err)
		}
		return nil
	})
}

func TestOpenStartsAnEmptyLog(t *testing.T) {
	directory := t.TempDir()
	store, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, store, "a")
	if fileInformation, err := os.Stat(filepath.Join(directory, "00000000.log")); err != nil || fileInformation.Size() != 0 {
		t.Errorf("the new log: %v, %v", fileInformation, err)
	}
	if err := store.Close(); err != nil {
		t.Error(err)
	}
}

func TestOpenReplaysTheLog(t *testing.T) {
	log, _ := twoRecords()
	store, path, err := openLog(t, log)
	if err != nil {
		t.Fatal(err)
	}
	requireAbsent(t, store, "a")
	requireGet(t, store, "b", "two", 1)
	requireGet(t, store, "c", "three", 2)
	if after, _ := os.ReadFile(path); len(after) != len(log) {
		t.Errorf("the open changed the log's size from %d to %d", len(log), len(after))
	}
}

// TestOpenTruncatesACommitThatACrashCutShort cuts the second record at every length. The store opens
// with the first commit alone and leaves the log as that commit and its marker.
func TestOpenTruncatesACommitThatACrashCutShort(t *testing.T) {
	log, second := twoRecords()
	for cut := second; cut < len(log)-headerBytes; cut++ {
		store, path, err := openLog(t, log[:cut])
		if err != nil {
			t.Fatalf("a log cut at %d of %d bytes: %v", cut, len(log), err)
		}
		requireGet(t, store, "a", "one", 1)
		requireAbsent(t, store, "c")
		if after, _ := os.ReadFile(path); len(after) != second {
			t.Errorf("a log cut at %d bytes is %d bytes after the open, and the first commit ends at %d", cut, len(after), second)
		}
	}
}

func TestOpenWritesTheMarkerOfAWholeLastRecord(t *testing.T) {
	log, _ := twoRecords()
	store, path, err := openLog(t, log[:len(log)-headerBytes])
	if err != nil {
		t.Fatal(err)
	}
	requireGet(t, store, "c", "three", 2)
	if after, _ := os.ReadFile(path); string(after) != string(log) {
		t.Errorf("the log is %d bytes after the open, and the log with the marker is %d", len(after), len(log))
	}
}

// TestOpenRefusesADamagedRecord flips one bit in each byte of the log in turn. A bit of the last
// marker leaves a log that opens with both commits, and every other bit is damage.
func TestOpenRefusesADamagedRecord(t *testing.T) {
	log, _ := twoRecords()
	for place := range log {
		damaged := append([]byte(nil), log...)
		damaged[place] ^= 4
		store, _, err := openLog(t, damaged)
		if place < len(log)-headerBytes {
			if err == nil {
				t.Errorf("a log with a flipped bit in byte %d of %d opens", place, len(log))
			}
		} else if err != nil {
			t.Errorf("a log with a flipped bit in its last marker: %v", err)
		} else {
			requireGet(t, store, "c", "three", 2)
		}
	}
}

// TestOpenRefusesALogWithoutASegmentNumber names logs that the store did not write.
func TestOpenRefusesALogWithoutASegmentNumber(t *testing.T) {
	for _, name := range []string{"notes.log", "1.log", "0000000a.log", "-0000001.log", "000000001.log", ".log"} {
		if _, err := openOn(newMemoryFileSystem(map[string][]byte{name: nil}), "d"); err == nil {
			t.Errorf("the store opened a directory that holds %s", name)
		}
	}
}

// TestOpenReplaysTheSegmentsFromTheCheckpointOn gives the store a checkpoint at segment 2 beside two older
// segments, and removes each segment in turn. The open needs neither older one, and it refuses a store without
// the newest one, which holds a commit.
func TestOpenReplaysTheSegmentsFromTheCheckpointOn(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	// The checkpoints keep the older segments.
	memory.keepsLogs = true
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"a", "b", "c"} {
		put(t, store, key, []byte("v"))
		if key != "c" {
			if err := store.Checkpoint(); err != nil {
				t.Fatal(err)
			}
		}
	}
	files := memory.volatile()
	if len(files) != 4 {
		t.Fatalf("the directory holds %d files", len(files))
	}
	for name, losesCommit := range map[string]bool{"00000000.log": false, "00000001.log": false, "00000002.log": true} {
		held := maps.Clone(files)
		delete(held, name)
		opened, err := openOn(newMemoryFileSystem(held), "d")
		if losesCommit {
			if err == nil {
				t.Errorf("the store opened without %s", name)
			}
			continue
		}
		if err != nil {
			t.Fatalf("without %s: %v", name, err)
		}
		requireGet(t, opened, "c", "v", 3)
	}
}

// TestEachSegmentAfterTheFirstStartsWithAMarker checks the segment that a checkpoint starts, and then the segment that
// an open finds empty, as a crash during the rotation leaves it.
func TestEachSegmentAfterTheFirstStartsWithAMarker(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	put(t, store, "a", []byte("v"))
	marker := encodeMarker(store.chainedChecksum)
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	files := memory.volatile()
	if held := files["00000001.log"]; !bytes.Equal(held, marker) {
		t.Errorf("the checkpoint's segment holds %x in place of the marker %x", held, marker)
	}
	files["00000001.log"] = nil
	reopened := newMemoryFileSystem(files)
	if store, err = openOn(reopened, "d"); err != nil {
		t.Fatal(err)
	}
	if held := reopened.volatile()["00000001.log"]; !bytes.Equal(held, marker) {
		t.Errorf("the reopened segment holds %x in place of the marker %x", held, marker)
	}
	put(t, store, "b", []byte("v"))
	if store, err = openOn(newMemoryFileSystem(reopened.volatile()), "d"); err != nil {
		t.Fatal(err)
	}
	requireGet(t, store, "b", "v", 2)
}

// TestOpenRefusesALogWithoutATree opens a log that holds commits and has no tree.
func TestOpenRefusesALogWithoutATree(t *testing.T) {
	log, _ := twoRecords()
	if _, err := openOn(newMemoryFileSystem(map[string][]byte{"00000000.log": log}), "d"); err == nil {
		t.Error("a store opened a log that has no tree")
	}
}

// TestOpenRefusesALostLogBeforeTheFirstCheckpoint removes the one segment of a store that holds a commit and no
// checkpoint.
func TestOpenRefusesALostLogBeforeTheFirstCheckpoint(t *testing.T) {
	log, _ := twoRecords()
	files := withLog(log)
	delete(files, "00000000.log")
	if _, err := openOn(newMemoryFileSystem(files), "d"); err == nil {
		t.Error("a store opened a tree whose log is lost")
	}
}

// TestOpenKeepsTheFilesOfAStoreThatItRefuses damages the tree of a store whose large values are in value files alone.
// The open must refuse the store, and the store must open with its values once it has its tree again.
func TestOpenKeepsTheFilesOfAStoreThatItRefuses(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	large := strings.Repeat("v", 5000)
	for _, key := range []string{"a", "b"} {
		put(t, store, key, []byte(large))
		if err := store.Checkpoint(); err != nil {
			t.Fatal(err)
		}
	}
	newest := store.root
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	files := memory.volatile()
	tree := files[treeName]
	// withSlots returns the tree with a change to each of its root slots.
	withSlots := func(change func(slot int, page []byte)) []byte {
		changed := bytes.Clone(tree)
		for slot := range 2 {
			change(slot, changed[slot*pageBytes:(slot+1)*pageBytes])
		}
		return changed
	}
	for name, damaged := range map[string][]byte{
		"a damaged newest root": withSlots(func(slot int, page []byte) {
			if uint64(slot) == newest.Generation%2 {
				page[pageHeaderBytes] ^= 1
			}
		}),
		"two damaged roots": withSlots(func(_ int, page []byte) { page[pageHeaderBytes] ^= 1 }),
		"roots of another format": withSlots(func(slot int, page []byte) {
			other := newest
			other.Magic, other.Generation = [4]byte{'G', 'L', 'B', '9'}, uint64(slot+2)
			_, encoded := rootPage(other)
			copy(page, encoded)
		}),
		"an empty tree": {},
		"no tree":       nil,
	} {
		held := maps.Clone(files)
		if held[treeName] = damaged; damaged == nil {
			delete(held, treeName)
		}
		refusing := newMemoryFileSystem(held)
		if _, err := openOn(refusing, "d"); err == nil {
			t.Errorf("%s: the store opened", name)
		}
		left := refusing.volatile()
		left[treeName] = tree
		opened, err := openOn(newMemoryFileSystem(left), "d")
		if err != nil {
			t.Errorf("%s: the store with its tree again: %v", name, err)
			continue
		}
		requireGet(t, opened, "a", large, 1)
		requireGet(t, opened, "b", large, 2)
	}
	for name := range files {
		if _, isValues := valueNumber(name); isValues {
			held := maps.Clone(files)
			delete(held, name)
			if _, err := openOn(newMemoryFileSystem(held), "d"); err == nil {
				t.Errorf("the store opened without the value file %s", name)
			}
		}
	}
}

// TestOpenRefusesADirectoryThatAnotherStoreHolds opens one directory twice, and from a second
// process, which TestMain turns into an open of the directory.
func TestOpenRefusesADirectoryThatAnotherStoreHolds(t *testing.T) {
	directory := t.TempDir()
	first, err := Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := Open(directory); err == nil {
		second.Close()
		t.Error("a second store opened the directory while the first held it")
	}
	otherProcess := func() error {
		opening := exec.Command(os.Args[0], "-test.run=^$")
		opening.Env = append(os.Environ(), "DISKEY_OPEN_DIRECTORY="+directory)
		return opening.Run()
	}
	if otherProcess() == nil {
		t.Error("a second process opened the directory while the first store held it")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if err := otherProcess(); err != nil {
		t.Errorf("a second process's open after the first store closed returned %v", err)
	}
}
