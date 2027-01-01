package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Options bound a store. CacheBytes bounds the decoded tree nodes that it keeps. A checkpoint is due once the changes in memory or
// the log's segment reach CheckpointBytes.
type Options struct {
	CacheBytes      int
	CheckpointBytes int
}

var DefaultOptions = Options{CacheBytes: 512 << 20, CheckpointBytes: 128 << 20}

// A Store is one directory's tree and log. Goroutines lock viewing, checkpointing, writing, reading, and holding in that order.
// checkpointing guards the free pages, value files, what is retired, and the frozen checkpoint. writing guards commits
// and the expiries, reading guards root, delta, frozen, and the log's place, and holding guards pinned. failed stops commits.
type Store struct {
	viewing                sync.RWMutex
	checkpointing, writing sync.Mutex
	reading                sync.RWMutex
	options                Options
	directory              string
	files                  fileSystem
	pages                  *pager
	root                   rootRecord
	free                   []uint32
	retired                []retiredPages
	valueFiles             []valueFile
	retiredFiles           []retiredValues
	delta, frozen          *index
	deltaExpiries          *index
	frozenExpiries         *index
	firstUnreadEntry       string
	frozenRoot             rootRecord
	frozenDeleted          []byte
	checkpointError        error
	deleted                *deletedKeys
	segment                uint32
	log                    file
	size                   int64
	chainedChecksum        uint32
	sequence               uint64
	marked                 bool
	failed                 error
	compression            *compression
	dictionaries           sync.Map
	holding                sync.Mutex
	pinned                 map[uint64]int
	lock                   *os.File
}

// Open opens the store that an existing directory holds, and starts an empty store in a directory without
// one. It replays the log after the last checkpoint, and it returns an error for a log that is damaged
// there, and for a directory that another open store holds, in this process or another.
func Open(directory string, options ...Options) (*Store, error) {
	lock, err := os.Open(directory)
	if err != nil {
		return nil, err
	}
	// The kernel releases the lock when the handle closes, which a process's end does too.
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("another store holds %s: %w", directory, err)
	}
	store, err := openOn(disk{}, directory, options...)
	if err != nil {
		lock.Close()
		return nil, err
	}
	store.lock = lock
	return store, nil
}

func openOn(files fileSystem, directory string, options ...Options) (*Store, error) {
	store := &Store{directory: directory, files: files, options: DefaultOptions, pinned: map[uint64]int{}}
	if len(options) > 0 {
		store.options = options[0]
	}
	entries, err := files.ReadDirectory(directory)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry, ".tmp") {
			files.Remove(filepath.Join(directory, entry))
		}
	}
	if err := store.load(); err != nil {
		// A load that fails after it took the tree leaves its files open.
		if store.pages != nil {
			store.pages.close()
		}
		if store.log != nil {
			store.log.Close()
		}
		return nil, err
	}
	return store, nil
}

func segmentPath(directory string, segment uint32) string {
	return filepath.Join(directory, fmt.Sprintf("%08d.log", segment))
}

func (store *Store) path(segment uint32) string { return segmentPath(store.directory, segment) }

// logSegments returns the numbers that the names of a directory's segments state, in order. A name that
// ends in .log and is not eight decimal digits is an error.
func logSegments(files fileSystem, directory string) ([]uint32, error) {
	entries, err := files.ReadDirectory(directory)
	if err != nil {
		return nil, err
	}
	var segments []uint32
	for _, entry := range entries {
		if number, isLog := strings.CutSuffix(entry, ".log"); isLog {
			segment, err := strconv.ParseUint(number, 10, 32)
			if err != nil || len(number) != 8 {
				return nil, fmt.Errorf("the directory holds %s, whose name states no segment number", entry)
			}
			segments = append(segments, uint32(segment))
		}
	}
	slices.Sort(segments)
	return segments, nil
}

// followingSegments returns the segments that follow a checkpoint, which must be consecutive from the root's one on.
func followingSegments(segments []uint32, root rootRecord) ([]uint32, error) {
	at, _ := slices.BinarySearch(segments, root.Segment)
	following := segments[at:]
	if len(following) == 0 {
		return nil, fmt.Errorf("the directory lacks the segment %d", root.Segment)
	}
	for i, segment := range following {
		if segment != root.Segment+uint32(i) {
			return nil, fmt.Errorf("the directory lacks the segment %d", root.Segment+uint32(i))
		}
	}
	return following, nil
}

// load reads the last checkpoint and replays the log after it into the store. It leaves the store's earlier files
// to its caller.
func (store *Store) load() (err error) {
	defer guard(&err)
	opened, err := store.files.OpenFile(filepath.Join(store.directory, treeName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	pages := newPager(store.files, store.directory, opened, store.options.CacheBytes)
	defer func() {
		if store.pages != pages {
			opened.Close()
		}
	}()
	segments, err := logSegments(store.files, store.directory)
	if err != nil {
		return err
	}
	entries, err := store.files.ReadDirectory(store.directory)
	if err != nil {
		return err
	}
	root, found, err := readRoot(pages)
	if err != nil {
		return err
	}
	if !found {
		// A crash during the first open leaves a tree within the root slots and empty segments alone.
		treeBytes, err := rewoundSize(opened)
		if err != nil {
			return err
		}
		isNew := treeBytes <= 2*int64(pageBytes) && !slices.ContainsFunc(entries, func(entry string) bool {
			_, isValues := valueNumber(entry)
			return isValues
		})
		for _, segment := range segments {
			logFile, err := store.files.OpenFile(store.path(segment), os.O_RDONLY, 0)
			if err != nil {
				return err
			}
			logBytes, err := rewoundSize(logFile)
			logFile.Close()
			if err != nil {
				return err
			}
			isNew = isNew && logBytes == 0
		}
		if !isNew {
			return fmt.Errorf("%s holds a store's files and no checkpoint, so its tree is damaged or missing", store.directory)
		}
		// The first segment's name is durable before the root that names it, so a root without its segment means that
		// the log is lost.
		first, err := store.files.OpenFile(store.path(0), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return err
		}
		if err := errors.Join(first.Close(), store.files.SyncDirectory(store.directory)); err != nil {
			return err
		}
		if !slices.Contains(segments, 0) {
			segments = slices.Insert(segments, 0, 0)
		}
		root = rootRecord{Magic: rootMagic, Generation: 1, Pages: 2}
	}
	// The log is checked before the first write, because the store may have trimmed the log of the older root, and the
	// value files that this root does not name may then hold the only copy of their values.
	following, err := followingSegments(segments, root)
	if err != nil {
		return err
	}
	// The root may be in the page cache alone, after a sync of it that failed or a kill. The write makes it
	// durable before a later checkpoint reuses the pages of the one before it.
	if err := writeRoot(pages, root); err != nil {
		return err
	}
	if root.Magic != rootMagic {
		// The root with the magic rootMagic goes into the other slot, as a checkpoint's does, so a power cut during its write
		// leaves the chosen root whole.
		root.Magic, root.Generation = rootMagic, root.Generation+1
		if err := writeRoot(pages, root); err != nil {
			return err
		}
	}
	store.free, store.valueFiles, store.deleted = pages.readMeta(root)
	store.pages, store.root = pages, root
	store.delta, store.deltaExpiries = newIndex(), newIndex()
	store.sequence, store.chainedChecksum, store.marked = root.Sequence, root.Checksum, true
	for _, held := range store.valueFiles {
		if name := filepath.Base(valuePath(store.directory, held.number)); !slices.Contains(entries, name) {
			return fmt.Errorf("the directory lacks the value file %s", name)
		}
	}
	// A crash before a checkpoint publishes its root, or before it removes dead value files, leaves value files
	// that the root does not name.
	var unnamedValueFiles []uint64
	for _, entry := range entries {
		if number, isValues := valueNumber(entry); isValues && !slices.ContainsFunc(store.valueFiles, func(held valueFile) bool { return held.number == number }) {
			unnamedValueFiles = append(unnamedValueFiles, number)
		}
	}
	store.retiredFiles = []retiredValues{{files: unnamedValueFiles}}
	if err := store.reclaim(); err != nil {
		return err
	}
	// named collects the dictionaries that compressed values name.
	named := map[uint32]bool{}
	for i, segment := range following {
		logFile, err := store.files.OpenFile(store.path(segment), os.O_RDWR, 0)
		if err != nil {
			return err
		}
		store.segment, store.log = segment, logFile
		size, err := rewoundSize(logFile)
		if err != nil {
			return err
		}
		// A commit that a crash cut short ends the last segment. Any other bad record, and a failed read, is an
		// error, because the records after it are lost.
		store.size, err = readRecords(logFile, segment, store.chainedChecksum, size, func(record logRecord) error {
			if record.isMarker {
				store.marked = true
				return nil
			}
			for _, currentChange := range record.changes {
				if currentChange.storedBytes != nil && binary.BigEndian.Uint32(currentChange.storedBytes) != 0 {
					named[binary.BigEndian.Uint32(currentChange.storedBytes)] = true
				}
			}
			store.applyChanges(store.delta, record.changes)
			store.deleted.record(record.changes, record.sequence)
			store.marked, store.chainedChecksum, store.sequence = false, record.chainedChecksum, record.sequence
			return nil
		})
		if err != nil {
			return err
		}
		if i < len(following)-1 {
			if store.size != size || !store.marked {
				return &damageError{segment, store.size, size}
			}
			if err := logFile.Close(); err != nil {
				return err
			}
			// The changes of a long log go into the tree on the way, so they stay within their bound.
			if store.due(1) {
				store.freeze(segment + 1)
				if err := store.merge(); err != nil {
					return err
				}
			}
			continue
		}
		// The next commit goes in the place of a commit that a crash cut short.
		if err := logFile.Truncate(store.size); err != nil {
			return err
		}
		if _, err := logFile.Seek(store.size, io.SeekStart); err != nil {
			return err
		}
		if err := logFile.Sync(); err != nil {
			return err
		}
		// A crash between a commit's sync and its marker leaves a whole record at the end, which is kept.
		// The marker follows a sync here too, because the record may be in the page cache alone. A crash during a
		// rotation leaves a later segment without the marker that starts it.
		if !store.marked || store.size == 0 && segment > 0 {
			if _, err := logFile.Write(encodeMarker(store.chainedChecksum)); err != nil {
				return err
			}
			if err := logFile.Sync(); err != nil {
				return err
			}
			store.size, store.marked = store.size+headerBytes, true
		}
	}
	for number := range named {
		if _, held := store.find(dictionaryKey(number)); !held {
			return fmt.Errorf("the log is damaged: a value is compressed with the dictionary %d, which the store lacks", number)
		}
	}
	return store.files.SyncDirectory(store.directory)
}

// applyChanges puts a record's changes into keys, which is delta or its clone, and their expiries into deltaExpiries. A
// delete stays as an item that hides the tree's key. The caller holds writing, or no other goroutine has the store.
func (store *Store) applyChanges(keys *index, changes []change) {
	// The expiries count toward the bound of the changes in memory.
	earlierBytes := store.deltaExpiries.bytes
	defer func() { keys.bytes += store.deltaExpiries.bytes - earlierBytes }()
	for _, currentChange := range changes {
		if replaced, found := keys.find(currentChange.key); found && replaced.hasExpiry {
			store.deltaExpiries.root = store.deltaExpiries.subtreeWithout(store.deltaExpiries.root, expiryKey(replaced.expiry, currentChange.key))
		}
		if currentChange.hasExpiry {
			added := expiryKey(currentChange.expiry, currentChange.key)
			store.deltaExpiries.set(added, item{})
			store.firstUnreadEntry = min(store.firstUnreadEntry, added)
		}
		if currentChange.isDelete {
			keys.set(currentChange.key, item{isDeleted: true})
			continue
		}
		// The bytes are copied, so the index holds none of the buffer that the record was read into.
		stored := slices.Clone(currentChange.logged())
		keys.set(currentChange.key, item{version: currentChange.version, logged: stored, length: uint32(len(stored)), isCompressed: currentChange.storedBytes != nil,
			expiry: currentChange.expiry, hasExpiry: currentChange.hasExpiry})
	}
}

// A closed store refuses every commit.
func (store *Store) Close() error {
	store.viewing.Lock()
	defer store.viewing.Unlock()
	store.checkpointing.Lock()
	defer store.checkpointing.Unlock()
	store.writing.Lock()
	defer store.writing.Unlock()
	store.reading.Lock()
	defer store.reading.Unlock()
	if store.failed == nil {
		store.failed = errors.New("the store is closed")
	}
	if store.lock != nil {
		defer store.lock.Close()
	}
	return errors.Join(store.log.Close(), store.pages.close())
}

// A Reader reads one state of the store, which no commit changes while View runs. Commits and checkpoints
// go on beside it.
type Reader struct{ snapshot }

// CommittedSequence returns the sequence number of the store's last commit, which is 0 for a store without one.
func (reader Reader) CommittedSequence() uint64 { return reader.sequence }

// View runs read on the store's state after its last commit. It returns an error for a damaged page that read reaches.
func (store *Store) View(read func(Reader) error) (err error) {
	store.viewing.RLock()
	defer store.viewing.RUnlock()
	state := store.pin()
	defer store.unpin(state)
	defer guard(&err)
	return read(Reader{state})
}

// pin returns the store's current state and keeps the pages of its tree until unpin. The caller holds viewing.
func (store *Store) pin() snapshot {
	store.reading.RLock()
	defer store.reading.RUnlock()
	store.holding.Lock()
	defer store.holding.Unlock()
	state := store.current()
	store.pinned[state.generation]++
	return state
}

// unpin releases a state of the store's present tree. The caller holds viewing.
func (store *Store) unpin(state snapshot) {
	store.holding.Lock()
	defer store.holding.Unlock()
	if store.pinned[state.generation]--; store.pinned[state.generation] == 0 {
		delete(store.pinned, state.generation)
	}
}

// ErrSnapshotEnded is the error of a read of a held snapshot that has ended (see docs/protocol.md).
var ErrSnapshotEnded = errors.New("the held snapshot ended")

// A HeldSnapshot keeps one state of the store readable from one View to the next, until Release.
// Views share mutex, and Release takes it alone.
type HeldSnapshot struct {
	mutex    sync.RWMutex
	state    snapshot
	released bool
}

// Hold returns the store's state after its last commit. The caller releases it.
func (store *Store) Hold() *HeldSnapshot {
	store.viewing.RLock()
	defer store.viewing.RUnlock()
	return &HeldSnapshot{state: store.pin()}
}

// View runs read on the held state, as Store.View does on the current one.
func (held *HeldSnapshot) View(read func(Reader) error) (err error) {
	held.mutex.RLock()
	defer held.mutex.RUnlock()
	if held.released {
		return ErrSnapshotEnded
	}
	store := held.state.store
	store.viewing.RLock()
	defer store.viewing.RUnlock()
	defer guard(&err)
	return read(Reader{held.state})
}

// Release ends the snapshot. A second call does nothing.
func (held *HeldSnapshot) Release() {
	held.mutex.Lock()
	defer held.mutex.Unlock()
	if held.released {
		return
	}
	store := held.state.store
	store.viewing.RLock()
	defer store.viewing.RUnlock()
	store.unpin(held.state)
	held.state, held.released = snapshot{}, true
}

// Get returns the value of a key and its version, the sequence number of its commit at the put.
func (reader Reader) Get(key []byte) (value []byte, version uint64, found bool, err error) {
	name := string(key)
	held, found := reader.find(name)
	if !found {
		return nil, 0, false, nil
	}
	value, err = reader.appendValue(nil, name, held)
	return value, held.version, true, err
}
