package store

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
)

// The kinds of the files that a backup holds. The tree's file has the number 0, and each other file has the number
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

// sendBackup is what a backup of the store in data holds: the pages of the last checkpoint's tree, the value
// files that it names, and each following segment through its last marker.
func sendBackup(source fileSystem, data string, add func(kind byte, number uint64, content io.Reader) error) error {
	pages, root, err := openSharedCheckpoint(source, data, treeName)
	if err != nil {
		return err
	}
	defer pages.close()
	valueFiles, err := pages.valueFilesOf(root)
	if err != nil {
		return err
	}
	opened := make([]file, len(valueFiles))
	for i, held := range valueFiles {
		if opened[i], err = source.OpenFile(valuePath(data, held.number), os.O_RDONLY, 0); err != nil {
			return err
		}
		defer opened[i].Close()
	}
	segments, err := logSegments(source, data)
	if err != nil {
		return err
	}
	following, err := followingSegments(segments, root)
	if err != nil {
		return err
	}
	// The ends are taken before any file is sent, so a slow reader leaves the commits that the backup holds as
	// they are. The bytes before a marker stay as they are.
	ends := make([]int64, len(following))
	checksum := root.Checksum
	for i, segment := range following {
		// A bad record that bytes follow is damage, and a second read tells it from a read that raced a writer.
		for attempt := 0; ; attempt++ {
			end, after, err := markedEnd(source, segmentPath(data, segment), segment, checksum, i == len(following)-1)
			if attempt == 0 && errors.As(err, new(*damageError)) {
				continue
			}
			if err != nil {
				return err
			}
			ends[i], checksum = end, after
			break
		}
	}
	if err := add(TreeFile, 0, &treeImage{tree: pages.file, root: root}); err != nil {
		return err
	}
	for i, held := range valueFiles {
		if err := add(ValueFile, held.number, &exactReader{opened[i], int64(held.size)}); err != nil {
			return err
		}
	}
	for i, segment := range following {
		logFile, err := source.OpenFile(segmentPath(data, segment), os.O_RDONLY, 0)
		if err != nil {
			return err
		}
		err = add(SegmentFile, uint64(segment), &exactReader{logFile, ends[i]})
		if err := errors.Join(err, logFile.Close()); err != nil {
			return err
		}
	}
	return nil
}

// markedEnd returns the offset after the last marker of the segment at path, whose records continue checksum, and
// the chained checksum there. The records after the last marker are a commit that awaits its marker.
// It is a function of its own so that its deferred close runs after each attempt.
func markedEnd(source fileSystem, path string, segment, checksum uint32, last bool) (end int64, after uint32, err error) {
	logFile, err := source.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return 0, 0, err
	}
	defer logFile.Close()
	size, err := rewoundSize(logFile)
	if err != nil {
		return 0, 0, err
	}
	after = checksum
	good, err := readRecords(logFile, segment, checksum, size, func(record logRecord) error {
		if record.isMarker {
			end, after = int64(record.end), record.chainedChecksum
		}
		return nil
	})
	// A segment ends at a marker before the next one starts, so an earlier one that ends elsewhere is damaged.
	if err == nil && !last && (good != size || end != good) {
		err = &damageError{segment, good, size}
	}
	return end, after, err
}

// A treeImage reads the pages of the tree's file that the root covers, with the root alone in its slot. A page
// that the checkpoint leaves unused reads as whatever it holds.
type treeImage struct {
	tree   file
	root   rootRecord
	offset int64
}

func (image *treeImage) Read(to []byte) (int, error) {
	to = to[:min(int64(len(to)), int64(image.root.Pages)*int64(pageBytes)-image.offset)]
	if len(to) == 0 {
		return 0, io.EOF
	}
	clear(to)
	if _, err := image.tree.ReadAt(to, image.offset); err != nil && err != io.EOF {
		return 0, err
	}
	for slot := range uint32(2) {
		page := make([]byte, pageBytes)
		if number, held := rootPage(image.root); number == slot {
			page = held
		}
		if at := int64(slot)*int64(pageBytes) - image.offset; at < int64(len(to)) && at+int64(len(page)) > 0 {
			copy(to[max(at, 0):], page[max(-at, 0):])
		}
	}
	image.offset += int64(len(to))
	return len(to), nil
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
		return fmt.Errorf("a backup holds no file of the kind %d with the number %d", kind, number)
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
