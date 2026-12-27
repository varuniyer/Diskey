package store

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// compressible returns n bytes of repetitive text, which deflate shrinks at every level.
func compressible(n int) []byte {
	return bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog "), n/44+1)[:n]
}

// compressedStore returns an empty store on memory whose commits compress values of at least minimum bytes.
func compressedStore(t testing.TB, minimum, level int) (*Store, *memoryFileSystem) {
	t.Helper()
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetCompression(minimum, level); err != nil {
		t.Fatal(err)
	}
	return store, memory
}

func put(t testing.TB, store *Store, key string, value []byte) {
	t.Helper()
	if err := store.Update(func(transaction *Transaction) error { transaction.Put([]byte(key), value); return nil }); err != nil {
		t.Fatal(err)
	}
}

func getFrom(store *Store, key string) (value []byte, version uint64, found bool, err error) {
	err = store.View(func(reader Reader) (err error) {
		value, version, found, err = reader.Get([]byte(key))
		return err
	})
	return value, version, found, err
}

func heldUnder(store *Store, key string) (held item, found bool) {
	store.View(func(Reader) error {
		held, found = store.find(key)
		return nil
	})
	return held, found
}

func compressedOf(store *Store, key string) bool {
	held, _ := heldUnder(store, key)
	return held.isCompressed
}

// flipped returns a store on a copy of files in which one bit of the named file's byte at offset differs.
func flipped(t *testing.T, files map[string][]byte, name string, offset, bit int) *Store {
	t.Helper()
	damaged := newMemoryFileSystem(files)
	damaged.names[name].data[offset] ^= 1 << bit
	store, err := openOn(damaged, "d")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestSetCompressionRefusesBadSettings(t *testing.T) {
	store, _ := compressedStore(t, 256, 5)
	for _, bad := range [][2]int{{-1, 5}, {256, 0}, {256, 10}, {256, -2}} {
		if err := store.SetCompression(bad[0], bad[1]); err == nil {
			t.Errorf("SetCompression(%d, %d) returned no error", bad[0], bad[1])
		}
	}
}

// TestCompressedRoundTrip puts values around the threshold and at the largest size, reads them back, and reopens
// the store to read them again.
func TestCompressedRoundTrip(t *testing.T) {
	store, memory := compressedStore(t, 256, 5)
	sizes := []int{0, 1, 255, 256, 257, 1000, 100000, maxValueBytes, maxValueBytes + 1}
	for _, size := range sizes {
		put(t, store, fmt.Sprint("k", size), compressible(size))
	}
	for _, size := range sizes {
		expected := size >= 256 && size <= maxValueBytes
		if got := compressedOf(store, fmt.Sprint("k", size)); got != expected {
			t.Errorf("a value of %d bytes is stored compressed: %v, and the threshold and maximum say %v", size, got, expected)
		}
	}
	check := func(store *Store, when string) {
		store.View(func(reader Reader) error {
			for _, size := range sizes {
				value, _, found, err := reader.Get([]byte(fmt.Sprint("k", size)))
				if err != nil || !found || !bytes.Equal(value, compressible(size)) {
					t.Errorf("%s: a value of %d bytes read back as %d bytes, found %v, %v", when, size, len(value), found, err)
				}
			}
			return nil
		})
	}
	check(store, "before a reopen")
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	check(store, "after a checkpoint")
	reopened, err := openOn(newMemoryFileSystem(memory.volatile()), "d")
	if err != nil {
		t.Fatal(err)
	}
	check(reopened, "after a reopen")
	if !compressedOf(reopened, "k100000") {
		t.Error("a reopened store forgot that a value is compressed")
	}
	if size := checkpointedBytes(memory.volatile()); size > 2*maxValueBytes+1<<20 {
		t.Errorf("the tree and the value files hold %d bytes", size)
	}
}

func TestIncompressibleValueStaysRaw(t *testing.T) {
	store, memory := compressedStore(t, 16, 9)
	random := rand.New(rand.NewPCG(1, 2))
	value := make([]byte, 1000)
	for i := range value {
		value[i] = byte(random.IntN(256))
	}
	put(t, store, "random", value)
	if compressedOf(store, "random") {
		t.Error("a value that deflate cannot shrink was stored compressed")
	}
	if !bytes.Contains(memory.volatile()["00000000.log"], value) {
		t.Error("the log lacks the raw bytes of an incompressible value")
	}
	requireGet(t, store, "random", string(value), 1)
}

func TestEveryLevelRoundTrips(t *testing.T) {
	for level := flate.BestSpeed; level <= flate.BestCompression; level++ {
		store, _ := compressedStore(t, 1, level)
		value := compressible(5000)
		put(t, store, "a", value)
		if !compressedOf(store, "a") {
			t.Errorf("level %d left a compressible value raw", level)
		}
		requireGet(t, store, "a", string(value), 1)
	}
}

// TestUncompressingStoreReadsCompressedValues opens a compressed log with a store on default settings.
func TestUncompressingStoreReadsCompressedValues(t *testing.T) {
	store, memory := compressedStore(t, 1, 5)
	put(t, store, "a", compressible(3000))
	plain, err := openOn(newMemoryFileSystem(memory.volatile()), "d")
	if err != nil {
		t.Fatal(err)
	}
	requireGet(t, plain, "a", string(compressible(3000)), 1)
	put(t, plain, "b", compressible(3000))
	if compressedOf(plain, "b") {
		t.Error("a store on default settings compressed a value")
	}
}

func TestTransactionReadsItsOwnPutBeforeCompression(t *testing.T) {
	store, _ := compressedStore(t, 1, 5)
	value := compressible(2000)
	err := store.Update(func(transaction *Transaction) error {
		transaction.Put([]byte("a"), value)
		got, _, found, err := transaction.Get([]byte("a"))
		if err != nil || !found || !bytes.Equal(got, value) {
			t.Errorf("a transaction read %d bytes of its own put, %v, %v", len(got), found, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestValueConditionOnCompressedKey checks a value condition against a compressed key, whose stored length differs
// from the value's.
func TestValueConditionOnCompressedKey(t *testing.T) {
	store, _ := compressedStore(t, 1, 5)
	value := compressible(2000)
	put(t, store, "a", value)
	put(t, store, "raw", []byte("x"))
	try := func(key string, held []byte) (applied bool) {
		err := store.Update(func(transaction *Transaction) (err error) {
			applied, err = transaction.Batch([]Condition{{Key: []byte(key), OnValue: true, Value: held}}, func() error { return nil })
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	if !try("a", value) || try("a", value[1:]) || try("a", append(bytes.Clone(value), 'x')) || !try("raw", []byte("x")) || try("raw", []byte("y")) {
		t.Error("a value condition disagrees with the stored values")
	}
}

// TestCompressedValueBitFlips flips bits of a compressed value's record, one at a time: its checksum, lengths,
// key, and first 64 stored bytes. A get must return only an error each time, and the neighbors must still read.
func TestCompressedValueBitFlips(t *testing.T) {
	store, memory := compressedStore(t, 1, 5)
	random := rand.New(rand.NewPCG(5, 6))
	value := make([]byte, 1500)
	for i := range value {
		value[i] = byte('a' + random.IntN(16))
	}
	put(t, store, "a", []byte("neighbor"))
	put(t, store, "b", value)
	put(t, store, "c", []byte("neighbor"))
	held, _ := heldUnder(store, "b")
	stored, err := store.current().appendStored(nil, "b", held)
	if err != nil || !held.isCompressed || isInline(held.length) {
		t.Fatalf("the value was stored raw or in its leaf, %v", err)
	}
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	files := memory.volatile()
	name, start := fileHolding(t, files, stored[:64])
	for offset := start - int(recordBytes("b", held.length)-uint64(held.length)); offset < start+64; offset++ {
		for bit := range 8 {
			damaged := flipped(t, files, name, offset, bit)
			got, _, _, err := getFrom(damaged, "b")
			if err == nil || !strings.Contains(err.Error(), "damaged") {
				t.Fatalf("flipping bit %d of byte %d of the stored value gave %d bytes and the error %v", bit, offset-start, len(got), err)
			}
			requireGet(t, damaged, "a", "neighbor", 1)
			requireGet(t, damaged, "c", "neighbor", 3)
		}
	}
	requireGet(t, store, "b", string(value), 2)
}

// logWithStoredValue returns a log of one commit that holds a compressed put of the given stored bytes under the key "a".
func logWithStoredValue(stored []byte) []byte {
	record := encodeRecord(1, []change{{key: "a", storedBytes: stored, version: 1}}, 0)
	return append(record, encodeMarker(binary.BigEndian.Uint32(record[8:]))...)
}

// storedFrom returns the compressed put's stored bytes of a value.
func storedFrom(value []byte) []byte {
	var out bytes.Buffer
	out.Write([]byte{0, 0, 0, 0})
	flateWriter, _ := flate.NewWriter(&out, flate.BestCompression)
	flateWriter.Write(value)
	flateWriter.Close()
	return out.Bytes()
}

// TestInflationBeyondTheLargestValueIsDamage stores a deflate stream whose output is one byte past the largest value.
// A get must refuse it without holding the whole output.
func TestInflationBeyondTheLargestValueIsDamage(t *testing.T) {
	for size, refused := range map[int]bool{maxValueBytes: false, maxValueBytes + 1: true} {
		store, err := openOn(newMemoryFileSystem(withLog(logWithStoredValue(storedFrom(make([]byte, size))))), "d")
		if err != nil {
			t.Fatal(err)
		}
		value, _, found, err := getFrom(store, "a")
		if !found || (err != nil) != refused || (err == nil) != (len(value) == size) {
			t.Errorf("a stream that inflates to %d bytes gave %d bytes, %v", size, len(value), err)
		}
	}
}

func TestDeflateStreamErrorsAreDamage(t *testing.T) {
	for name, stored := range map[string][]byte{
		"truncated":    storedFrom(compressible(2000))[:20],
		"not a stream": {0, 0, 0, 0, 0xff, 0xff, 0xff},
		"empty":        {0, 0, 0, 0},
	} {
		store, err := openOn(newMemoryFileSystem(withLog(logWithStoredValue(stored))), "d")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if value, _, _, err := getFrom(store, "a"); err == nil {
			t.Errorf("%s: a get returned %d bytes and no error", name, len(value))
		}
	}
}

func TestOpenRefusesACompressedPutWithoutAHeader(t *testing.T) {
	if _, err := openOn(newMemoryFileSystem(withLog(logWithStoredValue([]byte{0, 0}))), "d"); err == nil {
		t.Error("open accepted a compressed put whose stored bytes are shorter than the header")
	}
}

func TestOpenRefusesACompressedPutWithADictionaryNumber(t *testing.T) {
	stored := storedFrom(compressible(500))
	stored[3] = 1
	if _, err := openOn(newMemoryFileSystem(withLog(logWithStoredValue(stored))), "d"); err == nil {
		t.Error("open accepted a compressed put whose header names a dictionary")
	}
}

// fileHolding returns the name of the tree's file or value file that holds bytes, and their offset in it.
func fileHolding(t *testing.T, files map[string][]byte, held []byte) (name string, offset int) {
	t.Helper()
	for name, data := range files {
		if offset := bytes.Index(data, held); offset >= 0 && !strings.HasSuffix(name, ".log") {
			return name, offset
		}
	}
	t.Fatal("no file holds the bytes")
	return "", 0
}

// flipBit flips one bit of a file's byte at offset under a store that is open on the disk.
func flipBit(memory *memoryFileSystem, name string, offset int) {
	memory.mutex.Lock()
	defer memory.mutex.Unlock()
	memory.names[name].data[offset] ^= 0x10
}

// checkpointedBytes returns the size of the tree's file and the value files.
func checkpointedBytes(files map[string][]byte) (size int) {
	for name, data := range files {
		if !strings.HasSuffix(name, ".log") {
			size += len(data)
		}
	}
	return size
}

// compressedPrimary returns a store that holds 200 compressible values of 2000 bytes, and the files of its disk.
func compressedPrimary(t *testing.T) (*Store, *memoryFileSystem) {
	store, memory := compressedStore(t, 256, 5)
	for i := range 200 {
		put(t, store, fmt.Sprintf("key%03d", i), compressible(2000+i))
	}
	return store, memory
}

// TestReplicaAndBackupCopyStoredBytes checks that a replica and a backup hold the primary's log byte for byte, which
// is smaller than the values they carry, and that each reads the same values.
func TestReplicaAndBackupCopyStoredBytes(t *testing.T) {
	primary, memory := compressedPrimary(t)
	log := memory.volatile()["00000000.log"]
	if raw := 200 * 2000; len(log) > raw/5 {
		t.Fatalf("the primary's log holds %d bytes for %d bytes of compressible values", len(log), raw)
	}
	replicaMemory := newMemoryFileSystem(nil)
	replica, err := openOn(replicaMemory, "f")
	if err != nil {
		t.Fatal(err)
	}
	if err := pull(primary, replica, 4096); err != nil {
		t.Fatal(err)
	}
	if got := replicaMemory.volatile()["00000000.log"]; !bytes.Equal(got, log) {
		t.Errorf("the replica's log holds %d bytes and the primary's %d", len(got), len(log))
	}
	backups := newMemoryFileSystem(nil)
	summary, err := backupOn(memory, backups, "d", "b")
	if err != nil {
		t.Fatal(err)
	}
	if got := backups.volatile()["00000000.log"]; !bytes.Equal(got, log) || summary.Size != int64(len(backups.volatile()[treeName])+len(log)) {
		t.Errorf("the backup holds %d bytes of log in a summary of %d bytes, and the primary's log %d", len(got), summary.Size, len(log))
	}
	restored, err := openOn(newMemoryFileSystem(backups.volatile()), "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []*Store{replica, restored} {
		found, err := contents(store)
		if err != nil || len(found) != 200 || found["key007"] != string(compressible(2007)) {
			t.Errorf("a copy holds %d keys, %v", len(found), err)
		}
	}
}

func TestCheckpointKeepsValuesCompressed(t *testing.T) {
	store, memory := compressedPrimary(t)
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if size := checkpointedBytes(memory.volatile()); size > 200*2000/5 || !compressedOf(store, "key100") {
		t.Errorf("the tree and the value files hold %d bytes, and key100 is compressed: %v", size, compressedOf(store, "key100"))
	}
	requireGet(t, store, "key100", string(compressible(2100)), 101)
}

// TestVerifyAndCopiesCheckStoredBytesWithoutInflating gives each reader a compressed put whose stored bytes fail to
// inflate and whose checksum holds. Verify, a replica, a backup, and a checkpoint accept it, and a get returns the
// damaged-value error.
func TestVerifyAndCopiesCheckStoredBytesWithoutInflating(t *testing.T) {
	log := logWithStoredValue([]byte{0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff})
	if _, err := verifyBytes(log); err != nil {
		t.Errorf("verify returned %v", err)
	}
	memory := newMemoryFileSystem(withLog(log))
	backups := newMemoryFileSystem(nil)
	if _, err := backupOn(memory, backups, "d", "b"); err != nil {
		t.Errorf("backup returned %v", err)
	}
	store, err := openOn(newMemoryFileSystem(memory.volatile()), "d")
	if err != nil {
		t.Fatal(err)
	}
	replica, err := openOn(newMemoryFileSystem(nil), "f")
	if err != nil {
		t.Fatal(err)
	}
	if err := pull(store, replica, 4096); err != nil {
		t.Errorf("a pull returned %v", err)
	}
	if err := store.Checkpoint(); err != nil {
		t.Errorf("a checkpoint returned %v", err)
	}
	if _, _, _, err := getFrom(store, "a"); err == nil {
		t.Error("a get returned no error")
	}
}

// TestVerifyRefusesAFlippedBitInStoredBytes flips each bit of one compressed value's stored bytes and its checksum.
func TestVerifyRefusesAFlippedBitInStoredBytes(t *testing.T) {
	log := logWithStoredValue(storedFrom(compressible(300)))
	for offset := headerBytes + 8 + 1 + 4 + 1 + 8 + 4; offset < len(log)-headerBytes; offset++ {
		for bit := range 8 {
			damaged := bytes.Clone(log)
			damaged[offset] ^= 1 << bit
			if _, err := verifyBytes(damaged); err == nil {
				t.Fatalf("verify accepted a log with bit %d of byte %d flipped", bit, offset)
			}
		}
	}
}

// jsonLike returns n bytes of one JSON-like record layout with the number i in each field, so values of
// different i resemble each other.
func jsonLike(i, n int) []byte {
	record := fmt.Sprintf(`{"id":%d,"status":"active","owner":"user%d@example.org","labels":["alpha","beta","gamma"],"note":"measurement %d finished"},`, i, i%7, i)
	return bytes.Repeat([]byte(record), n/len(record)+1)[:n]
}

func setDictionary(t testing.TB, store *Store, number uint32, dictionary []byte) error {
	t.Helper()
	return store.Update(func(transaction *Transaction) error { return transaction.SetCompressionDictionary(number, dictionary) })
}

// headerOf returns the dictionary number that a stored value names.
func headerOf(t testing.TB, store *Store, key string) uint32 {
	t.Helper()
	held, found := heldUnder(store, key)
	if !found || !held.isCompressed {
		t.Fatalf("%q is not a compressed value", key)
	}
	stored, err := store.current().appendStored(nil, key, held)
	if err != nil {
		t.Fatal(err)
	}
	return binary.BigEndian.Uint32(stored)
}

func TestADictionaryShrinksTheValuesThatFollowIt(t *testing.T) {
	store, memory := compressedStore(t, 64, 5)
	sample := jsonLike(1, 300)
	put(t, store, "before", sample)
	if err := setDictionary(t, store, 4, jsonLike(2, 5000)); err != nil {
		t.Fatal(err)
	}
	put(t, store, "after", sample)
	if headerOf(t, store, "before") != 0 || headerOf(t, store, "after") != 4 {
		t.Errorf("the values name the dictionaries %d and %d", headerOf(t, store, "before"), headerOf(t, store, "after"))
	}
	before, _ := store.find("before")
	after, _ := store.find("after")
	if len(after.logged) >= len(before.logged) {
		t.Errorf("a value of %d bytes stores %d bytes without the dictionary and %d with it", len(sample), len(before.logged), len(after.logged))
	}
	check := func(store *Store, when string) {
		requireGet(t, store, "before", string(sample), 1)
		requireGet(t, store, "after", string(sample), 3)
		if t.Failed() {
			t.Fatalf("%s: a read failed", when)
		}
	}
	check(store, "before a reopen")
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	check(store, "after a checkpoint")
	reopened, err := openOn(newMemoryFileSystem(memory.volatile()), "d")
	if err != nil {
		t.Fatal(err)
	}
	check(reopened, "after a reopen")
	replica, err := openOn(newMemoryFileSystem(nil), "f")
	if err != nil {
		t.Fatal(err)
	}
	if err := pull(store, replica, 4096); err != nil {
		t.Fatal(err)
	}
	check(replica, "on a replica")
}

func TestACommitUsesTheHighestDictionaryOfTheCommitsBeforeIt(t *testing.T) {
	store, _ := compressedStore(t, 64, 5)
	for _, number := range []uint32{2, 9} {
		if err := setDictionary(t, store, number, jsonLike(int(number), 3000)); err != nil {
			t.Fatal(err)
		}
		put(t, store, fmt.Sprint("value", number), jsonLike(5, 400))
	}
	for number, key := range map[uint32]string{2: "value2", 9: "value9"} {
		if got := headerOf(t, store, key); got != number {
			t.Errorf("%s names the dictionary %d, not %d", key, got, number)
		}
		held, _ := heldUnder(store, key)
		requireGet(t, store, key, string(jsonLike(5, 400)), held.version)
	}
	err := store.Update(func(transaction *Transaction) error {
		if err := transaction.SetCompressionDictionary(12, jsonLike(1, 3000)); err != nil {
			return err
		}
		transaction.Put([]byte("same"), jsonLike(5, 400))
		return nil
	})
	if err != nil || headerOf(t, store, "same") != 9 {
		t.Errorf("a value in the commit of dictionary 12 names the dictionary %d, %v", headerOf(t, store, "same"), err)
	}
}

func TestSetCompressionDictionaryRefusesWhatItCannotStore(t *testing.T) {
	store, _ := compressedStore(t, 64, 5)
	if err := setDictionary(t, store, 5, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	for name, attempt := range map[string]func(*Transaction) error{
		"number 0": func(transaction *Transaction) error { return transaction.SetCompressionDictionary(0, []byte("abc")) },
		"no bytes": func(transaction *Transaction) error { return transaction.SetCompressionDictionary(6, nil) },
		"over 32 KiB": func(transaction *Transaction) error {
			return transaction.SetCompressionDictionary(6, make([]byte, 32<<10+1))
		},
		"the stored number": func(transaction *Transaction) error { return transaction.SetCompressionDictionary(5, []byte("abc")) },
		"a lower number":    func(transaction *Transaction) error { return transaction.SetCompressionDictionary(4, []byte("abc")) },
		"two in a commit": func(transaction *Transaction) error {
			return errors.Join(transaction.SetCompressionDictionary(8, []byte("abc")), transaction.SetCompressionDictionary(7, []byte("abc")))
		},
	} {
		if err := store.Update(attempt); !errors.Is(err, ErrDictionary) {
			t.Errorf("%s: the commit returned %v", name, err)
		}
	}
	if err := setDictionary(t, store, 6, make([]byte, 32<<10)); err != nil {
		t.Errorf("a dictionary of 32 KiB returned %v", err)
	}
	if got := store.current().highestDictionary(); got != 6 {
		t.Errorf("the highest dictionary is %d", got)
	}
}

func TestDictionaryValuesStayRaw(t *testing.T) {
	store, _ := compressedStore(t, 1, 5)
	if err := setDictionary(t, store, 1, jsonLike(1, 4000)); err != nil {
		t.Fatal(err)
	}
	if compressedOf(store, dictionaryKey(1)) {
		t.Error("a dictionary was stored compressed")
	}
}

// TestOpenRefusesAValueWhoseDictionaryIsAbsent opens a log whose compressed put names the dictionary 7.
func TestOpenRefusesAValueWhoseDictionaryIsAbsent(t *testing.T) {
	stored := storedFrom(compressible(500))
	stored[3] = 7
	_, err := openOn(newMemoryFileSystem(withLog(logWithStoredValue(stored))), "d")
	if err == nil || !strings.Contains(err.Error(), "damaged") || !strings.Contains(err.Error(), "dictionary 7") {
		t.Errorf("open returned %v", err)
	}
}

// TestDamagedDictionaryFailsEveryValueThatNamesIt flips bits of a dictionary in the tree, one at a time, and
// reads a value that names the dictionary. The read must return an error.
func TestDamagedDictionaryFailsEveryValueThatNamesIt(t *testing.T) {
	store, memory := compressedStore(t, 64, 5)
	dictionary := jsonLike(1, 200)
	if err := setDictionary(t, store, 1, dictionary); err != nil {
		t.Fatal(err)
	}
	put(t, store, "a", jsonLike(3, 500))
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	files := memory.volatile()
	name, start := fileHolding(t, files, dictionary)
	for offset := start; offset < start+len(dictionary); offset++ {
		for bit := range 8 {
			if value, _, _, err := getFrom(flipped(t, files, name, offset, bit), "a"); err == nil {
				t.Fatalf("flipping bit %d of byte %d of the dictionary left a read that returned %d bytes", bit, offset-start, len(value))
			}
		}
	}
}
