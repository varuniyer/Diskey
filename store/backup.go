package store

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
)

// The types of the files that a backup holds. The tree's file has the number 0, and each other file has the number
// that its name states.
const (
	TreeFile byte = iota + 1
	ValueFile
	SegmentFile
)

// Backup copies the store in the directory data into the empty directory to, as docs/backup.md states.
func Backup(data, to string) (Summary, error) { return backupOn(disk{}, disk{}, data, to) }

func backupOn(source, destination fileSystem, data, to string) (Summary, error) {
	backup, err := newBackup(destination, to)
	if err != nil {
		return Summary{}, err
	}
	defer backup.Abort()
	if err := sendBackup(source, data, backup.Add); err != nil {
		return Summary{}, err
	}
	return backup.Finish()
}

// SendBackup passes each file that a backup of the store holds to add, in the form that BackupWriter.Add takes.
// Commits and checkpoints run beside it.
func (store *Store) SendBackup(add func(kind byte, number uint64, content io.Reader) error) error {
	return sendBackup(store.files, store.directory, add)
}

// sendBackup passes each file of a backup of the store in data to add.
func sendBackup(source fileSystem, data string, add func(kind byte, number uint64, content io.Reader) error) error {
	snapshot, err := openBackup(source, data, nil)
	if err != nil {
		return err
	}
	defer snapshot.Close()
	start := int64(0)
	for _, held := range snapshot.Files {
		if err := add(held.Kind, held.Number, &exactReader{io.NewSectionReader(snapshot, start, held.Size), held.Size}); err != nil {
			return err
		}
		start += held.Size
	}
	return nil
}

// A BackupFile is one file of a backup. Kind holds its type, under another word because type is a Go keyword.
type BackupFile struct {
	Kind   byte
	Number uint64
	Size   int64
}

// ErrBackupChanged is the error of resuming a backup whose bytes a checkpoint may have changed.
var ErrBackupChanged = errors.New("the store has checkpointed since the backup started, so the backup cannot resume")

// A backupState states what fixes a backup's bytes: the checkpoint, and the end of the log that follows it.
type backupState struct {
	Root     rootRecord
	Segment  uint32
	End      uint64
	Checksum uint32
}

// A BackupSnapshot is one backup of a store: the files that Files lists, whose bytes ReadAt reads as one run, the
// tree's pages, the value files, and the segments through their markers. ID names those bytes to OpenBackup. A
// shared lock on the tree keeps them readable while commits and checkpoints run, until Close.
type BackupSnapshot struct {
	ID      []byte
	Files   []BackupFile
	Size    int64
	pages   *pager
	sources []io.ReaderAt
	opened  []file
}

// OpenBackup returns what a backup of the store holds now when id is empty. Otherwise it returns the backup that
// id names, or ErrBackupChanged once a checkpoint has followed it. Only a checkpoint reuses a page of the tree or
// removes a value file or a segment, and the log before a marker stays as it is, so a restart keeps the backup too.
func (store *Store) OpenBackup(id []byte) (*BackupSnapshot, error) {
	return openBackup(store.files, store.directory, id)
}

func (snapshot *BackupSnapshot) add(kind byte, number uint64, size int64, source io.ReaderAt) {
	snapshot.Files = append(snapshot.Files, BackupFile{kind, number, size})
	snapshot.sources = append(snapshot.sources, source)
	snapshot.Size += size
}

// ReadAt reads the bytes of the backup from offset, across the ends of its files. It fails when a file ends before
// the size that Files states.
func (snapshot *BackupSnapshot) ReadAt(to []byte, offset int64) (read int, err error) {
	start := int64(0)
	for i, held := range snapshot.Files {
		if at := offset + int64(read) - start; read < len(to) && at < held.Size {
			piece := to[read:][:min(int64(len(to)-read), held.Size-at)]
			found, err := snapshot.sources[i].ReadAt(piece, at)
			if read += found; found < len(piece) {
				if err == nil || err == io.EOF {
					err = io.ErrUnexpectedEOF
				}
				return read, err
			}
		}
		start += held.Size
	}
	if read < len(to) {
		err = io.EOF
	}
	return read, err
}

// Close releases the lock and the files.
func (snapshot *BackupSnapshot) Close() error {
	var errs []error
	for _, opened := range snapshot.opened {
		errs = append(errs, opened.Close())
	}
	snapshot.pages.close()
	return errors.Join(errs...)
}

func openSharedCheckpoint(files fileSystem, directory, name string) (*pager, rootRecord, error) {
	tree, err := files.OpenFile(filepath.Join(directory, name), os.O_RDONLY, 0)
	if err != nil {
		return nil, rootRecord{}, err
	}
	pages := newPager(files, directory, tree, 0)
	if err := files.Share(tree); err != nil {
		pages.close()
		return nil, rootRecord{}, err
	}
	root, found, err := readRoot(pages)
	if err != nil || !found {
		pages.close()
		return nil, rootRecord{}, errors.Join(err, fmt.Errorf("%s holds no checkpoint", directory))
	}
	return pages, root, nil
}

// openBackup returns what a backup of the store in data holds, as OpenBackup does.
func openBackup(source fileSystem, data string, id []byte) (snapshot *BackupSnapshot, err error) {
	pages, root, err := openSharedCheckpoint(source, data, treeName)
	if err != nil {
		return nil, err
	}
	held := &BackupSnapshot{pages: pages}
	defer func() {
		if err != nil {
			held.Close()
			snapshot = nil
		}
	}()
	open := func(path string) (file, error) {
		opened, err := source.OpenFile(path, os.O_RDONLY, 0)
		if err == nil {
			held.opened = append(held.opened, opened)
		}
		return opened, err
	}
	var stated backupState
	if len(id) > 0 {
		if read, err := binary.Decode(id, binary.BigEndian, &stated); err != nil || read != len(id) || stated.Root != root {
			return nil, ErrBackupChanged
		}
	}
	valueFiles, err := pages.valueFilesOf(root)
	if err != nil {
		return nil, err
	}
	held.add(TreeFile, 0, int64(root.Pages)*int64(pageBytes), treeImage{pages.file, root})
	for _, values := range valueFiles {
		opened, err := open(valuePath(data, values.number))
		if err != nil {
			return nil, err
		}
		held.add(ValueFile, values.number, int64(values.size), opened)
	}
	segments, err := logSegments(source, data)
	if err != nil {
		return nil, err
	}
	following, err := followingSegments(segments, root)
	if err != nil {
		return nil, err
	}
	if len(id) > 0 {
		at, found := slices.BinarySearch(following, stated.Segment)
		if !found {
			return nil, ErrBackupChanged
		}
		following = following[:at+1]
	}
	// The bytes before a marker stay as they are.
	last := backupState{Root: root, Checksum: root.Checksum}
	for i, segment := range following {
		// The last segment of a backup that resumes ends where it did.
		var limit *int64
		if len(id) > 0 && segment == stated.Segment {
			end := int64(stated.End)
			limit = &end
		}
		var end int64
		// A bad record that bytes follow is damage, and a second read tells it from a read that raced a writer.
		for attempt := 0; ; attempt++ {
			var after uint32
			end, after, err = markedEnd(source, segmentPath(data, segment), segment, last.Checksum, i == len(following)-1, limit)
			if attempt == 0 && errors.As(err, new(*damageError)) {
				continue
			}
			if err != nil {
				return nil, err
			}
			last.Segment, last.End, last.Checksum = segment, uint64(end), after
			break
		}
		opened, err := open(segmentPath(data, segment))
		if err != nil {
			return nil, err
		}
		held.add(SegmentFile, uint64(segment), end, opened)
	}
	if len(id) > 0 && last != stated {
		return nil, ErrBackupChanged
	}
	held.ID, _ = binary.Append(nil, binary.BigEndian, last)
	return held, nil
}

// markedEnd returns the offset after the last marker of the segment at path, whose records continue checksum, and the
// checksum there. A limit ends the reading, and a segment shorter than it is ErrBackupChanged. It is a function of
// its own so that its deferred close runs after each attempt.
func markedEnd(source fileSystem, path string, segment, checksum uint32, last bool, limit *int64) (end int64, after uint32, err error) {
	logFile, err := source.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return 0, 0, err
	}
	defer logFile.Close()
	size, err := rewoundSize(logFile)
	if err != nil {
		return 0, 0, err
	}
	if limit != nil {
		if *limit > size {
			return 0, 0, ErrBackupChanged
		}
		size = *limit
	}
	after = checksum
	good, err := readRecords(logFile, segment, checksum, size, func(record logRecord) error {
		if record.isMarker {
			end, after = int64(record.end), record.chainedChecksum
		}
		return nil
	})
	if err == nil && limit != nil && end != *limit {
		err = ErrBackupChanged
	}
	// A segment ends at a marker before the next one starts, so an earlier one that ends elsewhere is damaged.
	if err == nil && !last && (good != size || end != good) {
		err = &damageError{segment, good, size}
	}
	return end, after, err
}

// A treeImage reads the pages of the tree's file that the root covers, with the root alone in its slot. A page
// that the checkpoint leaves unused reads as whatever it holds.
type treeImage struct {
	tree file
	root rootRecord
}

func (image treeImage) ReadAt(to []byte, offset int64) (int, error) {
	clear(to)
	if _, err := image.tree.ReadAt(to, offset); err != nil && err != io.EOF {
		return 0, err
	}
	for slot := range uint32(2) {
		page := make([]byte, pageBytes)
		if number, held := rootPage(image.root); number == slot {
			page = held
		}
		if at := int64(slot)*int64(pageBytes) - offset; at < int64(len(to)) && at+int64(len(page)) > 0 {
			copy(to[max(at, 0):], page[max(-at, 0):])
		}
	}
	return len(to), nil
}

// A BackupWriter writes the files of a backup into a directory, which opens as a store only after Finish.
type BackupWriter struct {
	files     fileSystem
	directory string
	written   []string
	finished  bool
}

// NewBackup returns a writer of a backup into the empty directory to.
func NewBackup(to string) (*BackupWriter, error) { return newBackup(disk{}, to) }

func newBackup(files fileSystem, to string) (*BackupWriter, error) {
	existing, err := files.ReadDirectory(to)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return nil, fmt.Errorf("%s is not empty", to)
	}
	return &BackupWriter{files: files, directory: to}, nil
}

// temporaryTree is the path of the tree's file of the store in directory while it is being received.
func temporaryTree(directory string) string { return filepath.Join(directory, temporaryTreeName) }

// Add writes and syncs one file of the backup. The tree's file keeps a temporary name until Finish.
func (backup *BackupWriter) Add(kind byte, number uint64, content io.Reader) error {
	var name string
	switch {
	case kind == TreeFile && number == 0:
		name = temporaryTree(backup.directory)
	case kind == ValueFile:
		name = valuePath(backup.directory, number)
	case kind == SegmentFile && number <= math.MaxUint32:
		name = segmentPath(backup.directory, uint32(number))
	default:
		return fmt.Errorf("a backup holds no file of the type %d with the number %d", kind, number)
	}
	created, err := backup.files.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	backup.written = append(backup.written, name)
	buffered := bufio.NewWriterSize(created, 1<<20)
	if _, err = io.Copy(buffered, content); err == nil {
		err = buffered.Flush()
	}
	if err == nil {
		err = created.Sync()
	}
	return errors.Join(err, created.Close())
}

// Finish gives the tree's file its name only when the files verify.
func (backup *BackupWriter) Finish() (Summary, error) {
	final := filepath.Join(backup.directory, treeName)
	summary, err := verifyOn(backup.files, backup.directory, temporaryTreeName)
	// The segments' names are durable before the tree's name makes the backup one that opens.
	if err == nil {
		err = backup.files.SyncDirectory(backup.directory)
	}
	if err == nil {
		backup.written = append(backup.written, final)
		err = backup.files.Rename(temporaryTree(backup.directory), final)
	}
	if err == nil {
		err = backup.files.SyncDirectory(backup.directory)
	}
	backup.finished = err == nil
	return summary, err
}

// Abort removes what the writer wrote, unless Finish succeeded.
func (backup *BackupWriter) Abort() {
	if backup.finished {
		return
	}
	for _, name := range backup.written {
		backup.files.Remove(name)
	}
}

// An exactReader reads rest bytes of source and fails when source ends before them.
type exactReader struct {
	source io.Reader
	rest   int64
}

func (reader *exactReader) Read(to []byte) (int, error) {
	if reader.rest == 0 {
		return 0, io.EOF
	}
	read, err := reader.source.Read(to[:min(int64(len(to)), reader.rest)])
	if reader.rest -= int64(read); err == io.EOF {
		err = nil
		if reader.rest > 0 {
			err = io.ErrUnexpectedEOF
		}
	}
	return read, err
}
