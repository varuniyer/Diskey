package store

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// backedUp runs a backup on a memory disk whose store holds a log and an empty tree, into an empty memory
// disk, and returns the destination's files.
func backedUp(log []byte) (Summary, map[string][]byte, error) {
	destination := newMemoryFileSystem(nil)
	summary, err := backupOn(newMemoryFileSystem(withLog(log)), destination, "d", "b")
	return summary, destination.volatile(), err
}

// TestBackupOfAStore requires that a store that verifies is copied to one that opens with the source's
// contents, whose segments equal the source's.
func TestBackupOfAStore(t *testing.T) {
	for name, source := range map[string]map[string][]byte{
		"no bytes":         withLog(nil),
		"a workload's log": withLog(validLog()),
		"checkpoints": func() map[string][]byte {
			memory := newMemoryFileSystem(nil)
			runClean(t, memory, memory, workload(1))
			return memory.volatile()
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			destination := newMemoryFileSystem(nil)
			summary, err := backupOn(newMemoryFileSystem(source), destination, "d", "b")
			if err != nil {
				t.Fatal(err)
			}
			files := destination.volatile()
			for name, data := range files {
				if name != treeName && !bytes.Equal(data, source[name]) {
					t.Errorf("%s differs from the source's", name)
				}
			}
			if verified, err := verifyOn(newMemoryFileSystem(files), "b", treeName); err != nil || verified != summary {
				t.Fatalf("the backup returned %v and verify returned %v, %v", summary, verified, err)
			}
			original, err := openOn(newMemoryFileSystem(source), "d")
			if err != nil {
				t.Fatal(err)
			}
			want, err := contents(original)
			if err != nil {
				t.Fatal(err)
			}
			store, err := openGuarded(newMemoryFileSystem(files), "b")
			if err != nil {
				t.Fatal(err)
			}
			if found, err := contents(store); err != nil || !maps.Equal(found, want) || store.sequence != summary.Sequence || summary.Keys != len(want) {
				t.Fatalf("the restored store holds %s with sequence %d, %v, and the source holds %s, and the summary is %v", short(found), store.sequence, err, short(want), summary)
			}
		})
	}
}

// TestBackupStopsAtTheLastMarker gives the backup a segment whose end is a commit that awaits its marker,
// a commit and a partially written marker, a partially written commit, a header, and zeros. It must copy the records through the last marker.
func TestBackupStopsAtTheLastMarker(t *testing.T) {
	valid := validLog()
	_, ends, _ := referenceReplay(valid)
	last := len(ends) - 1
	commit := valid[ends[last-2]:ends[last-1]]
	for name, test := range map[string]struct {
		log       []byte
		backupEnd int
	}{
		"a commit without its marker":             {valid[:ends[last-1]], ends[last-2]},
		"a commit and a partially written marker": {valid[:ends[last]-1], ends[last-2]},
		"a partially written commit":              {append(bytes.Clone(valid[:ends[last]]), commit[:len(commit)/2]...), ends[last]},
		"a header alone":                          {append(bytes.Clone(valid[:ends[last]]), commit[:headerBytes]...), ends[last]},
		"zeros":                                   {append(bytes.Clone(valid[:ends[last]]), make([]byte, 40)...), ends[last]},
	} {
		t.Run(name, func(t *testing.T) {
			summary, files, err := backedUp(test.log)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(files["00000000.log"], valid[:test.backupEnd]) || summary.Size != int64(len(files[treeName])+test.backupEnd) || len(files) != 2 {
				t.Fatalf("the copy holds %d bytes of log, the summary %d, and the last marker ends at %d", len(files["00000000.log"]), summary.Size, test.backupEnd)
			}
		})
	}
}

// TestBackupRefusesDamage flips the first bit of each record's header in a valid log but the last marker's. The
// backup must fail and leave the destination empty, as it does for an empty directory.
func TestBackupRefusesDamage(t *testing.T) {
	valid := validLog()
	_, ends, _ := referenceReplay(valid)
	for entry := 0; entry < len(ends)-2; entry++ {
		damaged := bytes.Clone(valid)
		damaged[ends[entry]] ^= 1
		if summary, files, err := backedUp(damaged); err == nil || len(files) > 0 {
			t.Fatalf("flipping a bit of record %d gave the summary %v, the files %d, and the error %v", entry, summary, len(files), err)
		}
	}
	if _, err := backupOn(newMemoryFileSystem(nil), newMemoryFileSystem(nil), "d", "b"); err == nil {
		t.Fatal("an empty directory gave no error")
	}
}

// TestBackupNeedsAnEmptyDestination gives the backup a destination that holds a file.
func TestBackupNeedsAnEmptyDestination(t *testing.T) {
	nonEmptyDestination := newMemoryFileSystem(map[string][]byte{"other": {1}})
	if _, err := backupOn(newMemoryFileSystem(withLog(validLog())), nonEmptyDestination, "d", "b"); err == nil || len(nonEmptyDestination.volatile()) != 1 {
		t.Fatalf("a backup into a directory that holds a file returned %v and left %d files", err, len(nonEmptyDestination.volatile()))
	}
}

// TestBackupOnDisk backs up a store that stays open on the real disk and checks the copied files' names and
// modes and that the copy verifies.
func TestBackupOnDisk(t *testing.T) {
	data, to := t.TempDir(), t.TempDir()
	store, err := Open(data)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for i := range 20 {
		if err := commitStep(store, writerStep(i+1)); err != nil {
			t.Fatal(err)
		}
	}
	summary, err := Backup(data, to)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(to)
	if err != nil || len(entries) != 2 || entries[0].Name() != "00000000.log" || entries[1].Name() != treeName {
		t.Fatalf("the destination holds %v, %v", entries, err)
	}
	size := int64(0)
	for _, entry := range entries {
		fileInformation, err := entry.Info()
		if err != nil || fileInformation.Mode().Perm() != 0o600 {
			t.Fatalf("a copy has the mode %v, %v", fileInformation.Mode(), err)
		}
		size += fileInformation.Size()
	}
	if size != summary.Size {
		t.Fatalf("the copies hold %d bytes, and the summary says %d", size, summary.Size)
	}
	if verified, err := Verify(to); err != nil || verified != summary || summary.Sequence != 20 {
		t.Fatalf("verify returned %v, %v for the copy of a store at sequence 20, and the backup returned %v", verified, err, summary)
	}
	if _, err := Backup(data, to); err == nil {
		t.Fatal("a second backup into the same directory succeeded")
	}
	if _, err := Backup(data, filepath.Join(to, "missing")); err == nil {
		t.Fatal("a backup into a directory that does not exist succeeded")
	}
}

// TestBackupRefusesAShortEarlierSegment damages the end of a segment that an empty one follows. The source
// refuses to open, and a backup of it must fail and leave the destination empty.
func TestBackupRefusesAShortEarlierSegment(t *testing.T) {
	valid := validLog()
	flippedMarker := bytes.Clone(valid)
	flippedMarker[len(valid)-1] ^= 1
	for name, log := range map[string][]byte{"a cut marker": valid[:len(valid)-1], "a flipped marker": flippedMarker, "no marker": valid[:len(valid)-headerBytes]} {
		files := withLog(log)
		files["00000001.log"] = nil
		if _, err := openOn(newMemoryFileSystem(files), "d"); err == nil {
			t.Fatalf("%s: the source opened", name)
		}
		destination := newMemoryFileSystem(nil)
		if summary, err := backupOn(newMemoryFileSystem(files), destination, "d", "b"); err == nil || len(destination.volatile()) > 0 {
			t.Errorf("%s: the backup returned %v, %v and left %d files", name, summary, err, len(destination.volatile()))
		}
	}
}

// An observedFileSystem calls before ahead of each call that reaches the disk through it, passing the call's
// name, or seek-end for a seek to the end of a file. A test steps a store there, between two calls of a backup.
type observedFileSystem struct {
	fileSystem
	before func(name string)
}

type observedFile struct {
	file
	before func(name string)
}

func (observed observedFileSystem) OpenFile(name string, flag int, mode os.FileMode) (file, error) {
	observed.before("open")
	opened, err := observed.fileSystem.OpenFile(name, flag, mode)
	if err != nil {
		return nil, err
	}
	return observedFile{opened, observed.before}, nil
}

func (observed observedFileSystem) Share(opened file) error {
	return observed.fileSystem.Share(opened.(observedFile).file)
}

func (observed observedFileSystem) Shared(opened file) bool {
	return observed.fileSystem.Shared(opened.(observedFile).file)
}

func (observed observedFileSystem) ReadDirectory(directory string) ([]string, error) {
	observed.before("readdir")
	return observed.fileSystem.ReadDirectory(directory)
}

func (observed observedFile) Read(to []byte) (int, error) {
	observed.before("read")
	return observed.file.Read(to)
}

func (observed observedFile) ReadAt(to []byte, offset int64) (int, error) {
	observed.before("readat")
	return observed.file.ReadAt(to, offset)
}

func (observed observedFile) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekEnd {
		observed.before("seek-end")
	} else {
		observed.before("seek")
	}
	return observed.file.Seek(offset, whence)
}

// entriesOf returns every entry of a store with its version.
func entriesOf(store *Store) (entries []Entry, err error) {
	err = store.View(func(reader Reader) (err error) {
		entries, _, err = reader.Scan(Range{}, false, math.MaxInt)
		return err
	})
	return entries, err
}

// TestBackupBetweenCalls runs one step of a workload, a commit, a checkpoint, or a reopen, between each two
// calls that a backup makes to the source. The backup must succeed and hold what the source held when the
// backup took the size of its last segment.
func TestBackupBetweenCalls(t *testing.T) {
	runs := 0
	for seed := uint64(1); seed <= 3; seed++ {
		steps := workload(seed)
		// The states of a run without a backup, by sequence number, are what a backup may hold.
		clean := newMemoryFileSystem(nil)
		store, err := openOn(clean, "d")
		if err != nil {
			t.Fatal(err)
		}
		states := map[uint64][]Entry{}
		for i, workloadStep := range steps {
			if store, err = runStep(store, clean, workloadStep); err != nil && err != errCondition {
				t.Fatalf("step %d: %v", i, err)
			}
			if states[store.sequence], err = entriesOf(store); err != nil {
				t.Fatal(err)
			}
		}
		for i, workloadStep := range steps {
			// A run with the step at call -1 counts the calls. Each later run puts the step before one call.
			for point, calls := -1, 0; point < calls || point == -1; point++ {
				memory := newMemoryFileSystem(nil)
				store, err := openOn(memory, "d")
				if err != nil {
					t.Fatal(err)
				}
				for _, earlier := range steps[:i] {
					if store, err = runStep(store, memory, earlier); err != nil && err != errCondition {
						t.Fatal(err)
					}
				}
				seen, sequenceAtSize, taken := 0, uint64(0), false
				source := observedFileSystem{memory, func(name string) {
					if seen == point {
						store, _ = runStep(store, memory, workloadStep)
					}
					seen++
					// Each listing starts an attempt, and the first seek to the end of the segment takes its size.
					if name == "readdir" {
						taken = false
					} else if name == "seek-end" && !taken {
						sequenceAtSize, taken = store.sequence, true
					}
				}}
				destination := newMemoryFileSystem(nil)
				summary, err := backupOn(source, destination, "d", "b")
				if point == -1 {
					calls = seen
				}
				where := fmt.Sprintf("workload %d, step %d (%s) before call %d of %d", seed, i, workloadStep.name, point, calls)
				if err != nil {
					t.Fatalf("%s: %v", where, err)
				}
				runs++
				restoredStore, err := openGuarded(newMemoryFileSystem(destination.volatile()), "b")
				if err != nil {
					t.Fatalf("%s: %v", where, err)
				}
				found, err := entriesOf(restoredStore)
				if err != nil || summary.Sequence != sequenceAtSize || restoredStore.sequence != sequenceAtSize || !reflect.DeepEqual(found, states[sequenceAtSize]) {
					t.Fatalf("%s: the backup has sequence %d, the store had %d when the backup took its size, and the restored store holds %d entries at sequence %d against %d entries of that sequence, %v", where, summary.Sequence, sequenceAtSize, len(found), restoredStore.sequence, len(states[sequenceAtSize]), err)
				}
			}
		}
	}
	t.Logf("%d backups ran, each with one step of the workload before a different call of the backup.", runs)
}

// TestBackupPowerCut cuts the power after each operation that a backup writes to its destination. A state that
// the power cut leaves may hold the temporary file, and one that holds the tree must verify and equal the
// backup that the command returns. Once the backup has returned, every state must hold the tree.
func TestBackupPowerCut(t *testing.T) {
	prefixes, states, violations := 0, 0, 0
	for seed := uint64(1); seed <= 3; seed++ {
		steps := workload(seed)
		for i := 0; i <= len(steps); i += 3 {
			memory := newMemoryFileSystem(nil)
			store, err := openOn(memory, "d")
			if err != nil {
				t.Fatal(err)
			}
			for _, earlier := range steps[:i] {
				if store, err = runStep(store, memory, earlier); err != nil && err != errCondition {
					t.Fatal(err)
				}
			}
			destination := newMemoryFileSystem(nil)
			summary, err := backupOn(memory, destination, "d", "b")
			if err != nil {
				t.Fatal(err)
			}
			final, returned := destination.volatile(), len(destination.operations)
			base := newPowerCutBase(nil)
			for n := 0; n <= returned; n++ {
				if n > 0 {
					base.advance(destination.operations[n-1])
				}
				prefixes++
				base.states(rand.New(rand.NewPCG(seed, uint64(i*1000+n))), 64, func(files map[string][]byte, description string) {
					states++
					fail := func(format string, arguments ...any) {
						if violations++; violations <= 8 {
							t.Errorf("workload %d, %d steps, power cut after operation %d of %d, state [%s]: %s", seed, i, n, returned, description, fmt.Sprintf(format, arguments...))
						}
					}
					_, held := files[treeName]
					if n == returned && !held {
						fail("the backup returned and the power cut lost the tree")
					}
					for name := range files {
						if _, expected := final[name]; !expected && name != treeName+".tmp" {
							fail("the directory holds %s", name)
						}
					}
					if held {
						if got, err := verifyOn(newMemoryFileSystem(files), "d", treeName); err != nil || got != summary {
							fail("the store verifies as %v, %v and the backup is %v", got, err, summary)
						}
					}
				})
			}
		}
	}
	t.Logf("The test cut the power after %d prefixes of the backups' operations, which left %d distinct states, and %d were violations.", prefixes, states, violations)
}

// TestBackupFaults fails each call of a backup in turn on the source and on the destination, alone and with every
// later call of its name, and on the destination again with every removal failing. A failed backup leaves its
// destination empty, or a temporary tree or a verifying store when a removal failed, and the source commits.
func TestBackupFaults(t *testing.T) {
	steps := workload(1)
	points, failures := 0, 0
	for _, upTo := range []int{len(steps) / 2, len(steps)} {
		prepare := func() (*memoryFileSystem, *Store) {
			memory := newMemoryFileSystem(nil)
			store, err := openOn(memory, "d")
			if err != nil {
				t.Fatal(err)
			}
			for _, workloadStep := range steps[:upTo] {
				if store, err = runStep(store, memory, workloadStep); err != nil && err != errCondition {
					t.Fatal(err)
				}
			}
			return memory, store
		}
		memory, store := prepare()
		if _, err := contents(store); err != nil {
			t.Fatal(err)
		}
		counting, baseline := newMemoryFileSystem(nil), maps.Clone(memory.counts)
		if _, err := backupOn(memory, counting, "d", "b"); err != nil {
			t.Fatal(err)
		}
		for _, onSource := range []bool{true, false} {
			for _, injection := range injections {
				called := counting.counts[injection.name]
				if onSource {
					called = memory.counts[injection.name] - baseline[injection.name]
				}
				for _, variant := range []string{"alone", "repeating", "with failing removals"} {
					repeating, removalsFail := variant == "repeating", variant == "with failing removals"
					if removalsFail && onSource {
						continue
					}
					for index := range called {
						source, store := prepare()
						before, err := contents(store)
						if err != nil {
							t.Fatal(err)
						}
						destination := newMemoryFileSystem(nil)
						target, first := destination, index
						if onSource {
							target, first = source, source.counts[injection.name]+index
						}
						injected := injection.fault
						target.inject = func(faultCall call) *fault {
							if faultCall.name == injection.name && (faultCall.index == first || (repeating && faultCall.index > first)) {
								return &injected
							}
							if removalsFail && faultCall.name == "remove" {
								return &fault{err: errDiskFault}
							}
							return nil
						}
						operations := len(source.operations)
						_, err = backupOn(source, destination, "d", "b")
						target.inject = nil
						points++
						fail := func(format string, arguments ...any) {
							if failures++; failures <= 8 {
								t.Errorf("%s: %s", fmt.Sprintf("%s on the %s, call %d of its name, %s, after %d steps", injection.label, map[bool]string{true: "source", false: "destination"}[onSource], index, variant, upTo), fmt.Sprintf(format, arguments...))
							}
						}
						files := destination.volatile()
						if err == nil {
							fail("the backup returned nil")
						}
						if err != nil && !removalsFail && len(files) > 0 {
							fail("the backup failed with %v and the destination holds %v", err, slices.Sorted(maps.Keys(files)))
						}
						for name := range files {
							if _, isValues := valueNumber(name); !isValues && name != treeName && name != temporaryTreeName && !strings.HasSuffix(name, ".log") {
								fail("the destination holds %s", name)
							}
						}
						if _, held := files[treeName]; held {
							if _, verifyErr := verifyOn(newMemoryFileSystem(files), "b", treeName); verifyErr != nil {
								fail("the store of a failed backup fails verify with %v", verifyErr)
							}
						}
						if len(source.operations) != operations {
							fail("the backup changed the source disk")
						}
						if err := commitStep(store, step{changes: []change{{key: "~after", value: []byte("backup")}}}); err != nil {
							fail("a commit after the backup failed with %v", err)
							continue
						}
						store.Close()
						again, err := openGuarded(newMemoryFileSystem(source.volatile()), "d")
						if err != nil {
							fail("the open after the backup failed with %v", err)
							continue
						}
						expected := maps.Clone(before)
						expected["~after"] = "backup"
						if found, err := contents(again); err != nil || !maps.Equal(found, expected) {
							fail("after a commit and a reopen the source holds %s, %v and the model holds %s", short(found), err, short(expected))
						}
					}
				}
			}
		}
	}
	t.Logf("A fault ran at %d points of a backup with %d violations.", points, failures)
}

// TestBackupWriterRefusesWhatABackupDoesNotHold gives a writer a file of each shape that a backup lacks, a file
// twice, and a file whose content ends early. Each fails, and Abort leaves the directory empty.
func TestBackupWriterRefusesWhatABackupDoesNotHold(t *testing.T) {
	destination := newMemoryFileSystem(nil)
	backup, err := newBackup(destination, "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.Add(BackupFile{Kind: SegmentFile}, strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	for name, held := range map[string]BackupFile{
		"no type":               {},
		"an unknown type":       {Kind: SegmentFile + 1},
		"a second tree":         {Kind: TreeFile, Number: 1},
		"a segment past 32 bit": {Kind: SegmentFile, Number: 1 << 32},
		"a file twice":          {Kind: SegmentFile},
		"an early end":          {Kind: ValueFile, Number: 1, Size: 1},
	} {
		if err := backup.Add(held, strings.NewReader("")); err == nil {
			t.Errorf("%s: the writer took it", name)
		}
	}
	backup.Abort()
	if files := destination.volatile(); len(files) > 0 {
		t.Errorf("an aborted backup left %v", slices.Sorted(maps.Keys(files)))
	}
}

// TestABackupSnapshotReadsItsBytesFromAnyOffset commits and checkpoints after a snapshot is taken, and requires
// reads from any offset, across the files' ends too, to give the bytes of the first read in the files that the
// root's checkpoint uses, and a shortened file to fail a read.
func TestABackupSnapshotReadsItsBytesFromAnyOffset(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	put(t, store, "large", bytes.Repeat([]byte("v"), 100_000))
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	put(t, store, "small", []byte("v"))
	snapshot, err := store.OpenBackup(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	first := make([]byte, snapshot.Size)
	if _, err := snapshot.ReadAt(first, 0); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		put(t, store, "large", bytes.Repeat([]byte{byte(i)}, 100_000))
		if err := store.Checkpoint(); err != nil {
			t.Fatal(err)
		}
	}
	for offset := int64(0); offset < snapshot.Size; offset += 4999 {
		got := make([]byte, min(70_001, snapshot.Size-offset))
		if _, err := snapshot.ReadAt(got, offset); err != nil || !bytes.Equal(got, first[offset:][:len(got)]) {
			t.Fatalf("a read of %d bytes at %d differs from the first read, %v", len(got), offset, err)
		}
	}
	if read, err := snapshot.ReadAt(make([]byte, 10), snapshot.Size-4); read != 4 || err != io.EOF {
		t.Errorf("a read past the end returned %d, %v", read, err)
	}
	last := snapshot.Files[len(snapshot.Files)-1]
	snapshot.Files[len(snapshot.Files)-1].Size += 1 << 20
	if _, err := snapshot.ReadAt(make([]byte, last.Size+1<<20), snapshot.Size-last.Size); err != io.ErrUnexpectedEOF {
		t.Errorf("a read of a file that ends early returned %v", err)
	}
}

// TestAResumedBackupIsTheSameUntilACheckpoint requires an ID to open the same bytes while commits follow and after
// a reopening, and to be refused after a checkpoint and when it states another end of the log.
func TestAResumedBackupIsTheSameUntilACheckpoint(t *testing.T) {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	put(t, store, "large", bytes.Repeat([]byte("v"), 100_000))
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	put(t, store, "small", []byte("v"))
	read := func(id []byte) (*BackupSnapshot, []byte) {
		t.Helper()
		snapshot, err := store.OpenBackup(id)
		if err != nil {
			t.Fatal(err)
		}
		content := make([]byte, snapshot.Size)
		if _, err := snapshot.ReadAt(content, 0); err != nil {
			t.Fatal(err)
		}
		if err := snapshot.Close(); err != nil {
			t.Fatal(err)
		}
		return snapshot, content
	}
	first, content := read(nil)
	same := func(when string) {
		t.Helper()
		again, got := read(first.ID)
		if !slices.Equal(again.Files, first.Files) || !bytes.Equal(again.ID, first.ID) || !bytes.Equal(got, content) {
			t.Fatalf("the backup differs %s", when)
		}
	}
	refused := func(when string, id []byte) {
		t.Helper()
		if _, err := store.OpenBackup(id); err != ErrBackupChanged {
			t.Errorf("%s: %v", when, err)
		}
	}
	for i := range 3 {
		put(t, store, fmt.Sprint("more", i), []byte("v"))
		same("after a commit")
	}
	for name, at := range map[string]int{"a cut ID": -1, "another end": len(first.ID) - 5, "another checksum": len(first.ID) - 1, "another segment": len(first.ID) - 13, "another checkpoint": 11} {
		id := bytes.Clone(first.ID)
		if at < 0 {
			id = id[:len(id)-1]
		} else {
			id[at]++
		}
		refused(name, id)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if store, err = openOn(memory, "d"); err != nil {
		t.Fatal(err)
	}
	same("after a reopening")
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	refused("after a checkpoint", first.ID)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}
