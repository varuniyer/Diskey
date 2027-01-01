package store

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"hash/crc32"
	"io"
	"maps"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// A referenceItem is the bytes that the log holds for a key, which are the stored bytes of a compressed put, and the
// 8 bytes of the put's expiry, which are empty for a put without one.
type referenceItem struct {
	logged     string
	expiry     string
	compressed bool
}

// noDictionary is the dictionary number of stored bytes that deflate compressed without a dictionary.
const noDictionary = "\x00\x00\x00\x00"

// A referenceState is what the valid records up to one place leave: each key's item, the value of each key whose
// read succeeds, and the numbers of the dictionaries that their compressed puts named.
type referenceState struct {
	held   map[string]referenceItem
	values map[string]string
	named  map[string]bool
}

// referenceStates reads a log by the format's rules, in code apart from the store's replay. It returns
// the state after each valid record and marker, the offset after each, and whether the bytes after
// the last one are nothing or a commit that a power cut interrupted, which the store truncates.
func referenceStates(log []byte) (states []referenceState, ends []int, tail bool) {
	state := referenceState{map[string]referenceItem{}, map[string]string{}, map[string]bool{}}
	states, ends = append(states, state), append(ends, 0)
	chainedChecksum := uint32(0)
	at := 0
	for {
		if len(log)-at < 12 {
			return states, ends, true
		}
		length := binary.BigEndian.Uint32(log[at:])
		if binary.BigEndian.Uint32(log[at+4:]) != ^length {
			// A header that fails its complement check is a partially written one when only zeros follow it.
			return states, ends, len(bytes.Trim(log[at+12:], "\x00")) == 0
		}
		end := at + 12 + int(length)
		if end > len(log) {
			return states, ends, true
		}
		payload := log[at+12 : end]
		checksum := crc32.Update(chainedChecksum, castagnoli, payload)
		next := referenceState{maps.Clone(state.held), maps.Clone(state.values), maps.Clone(state.named)}
		if checksum != binary.BigEndian.Uint32(log[at+8:]) || !referenceApply(next, payload) {
			return states, ends, len(bytes.Trim(log[end:], "\x00")) == 0
		}
		state, chainedChecksum, at = next, checksum, end
		states, ends = append(states, state), append(ends, at)
	}
}

// referenceReplay returns the values that reads return after each valid record and marker of a log, with the
// offsets and the tail of referenceStates.
func referenceReplay(log []byte) (models []map[string]string, ends []int, tail bool) {
	states, ends, tail := referenceStates(log)
	for _, state := range states {
		models = append(models, state.values)
	}
	return models, ends, tail
}

// referenceApply applies one payload's changes and reports whether the payload is well formed. A marker has
// no payload. Each change starts with 0 for a put, 1 for a delete, 2 for a compressed put, 3 for a put with an expiry,
// or 4 for a compressed put with one, and keeps its lengths inside the payload. A compressed put's stored bytes start with the 4 bytes of their dictionary's number.
func referenceApply(state referenceState, payload []byte) bool {
	if len(payload) == 0 {
		return true
	}
	if len(payload) < 8 {
		return false
	}
	payload = payload[8:]
	field := func() ([]byte, bool) {
		if len(payload) < 4 {
			return nil, false
		}
		length := int(binary.BigEndian.Uint32(payload))
		if length > len(payload)-4 {
			return nil, false
		}
		content := payload[4 : 4+length]
		payload = payload[4+length:]
		return content, true
	}
	// read sets the value that a read of a key returns. A compressed put reads when its dictionary is none or a put
	// that the state holds, and its stored bytes inflate under that dictionary to at most 64 MiB.
	read := func(key string) {
		delete(state.values, key)
		held, found := state.held[key]
		if !found {
			return
		}
		set := func(value string) {
			if state.values[key] = value; held.expiry != "" {
				state.values[key] = expiring(value, binary.BigEndian.Uint64([]byte(held.expiry)))
			}
		}
		if !held.compressed {
			set(held.logged)
			return
		}
		var dictionary []byte
		if number := held.logged[:4]; number != noDictionary {
			dictionaryItem, found := state.held["\x00"+number]
			if !found || dictionaryItem.compressed {
				return
			}
			dictionary = []byte(dictionaryItem.logged)
		}
		inflated, err := io.ReadAll(io.LimitReader(flate.NewReaderDict(strings.NewReader(held.logged[4:]), dictionary), 64<<20+1))
		if err == nil && len(inflated) <= 64<<20 {
			set(string(inflated))
		}
	}
	for len(payload) > 0 {
		tag := payload[0]
		payload = payload[1:]
		key, whole := field()
		if !whole || tag > 4 {
			return false
		}
		if tag == 1 {
			delete(state.held, string(key))
		} else {
			if len(payload) < 8 {
				return false
			}
			payload = payload[8:]
			compressed, expiry := tag == 2 || tag == 4, ""
			if tag > 2 {
				if len(payload) < 8 {
					return false
				}
				expiry, payload = string(payload[:8]), payload[8:]
			}
			logged, whole := field()
			if !whole || compressed && len(logged) < 4 {
				return false
			}
			state.held[string(key)] = referenceItem{string(logged), expiry, compressed}
			if compressed && string(logged[:4]) != noDictionary {
				state.named[string(logged[:4])] = true
			}
		}
		read(string(key))
		// A change of a dictionary changes the read of each value that names it.
		if len(key) == 5 && key[0] == 0 {
			for other, held := range state.held {
				if held.compressed && held.logged[:4] == string(key[1:]) {
					read(other)
				}
			}
		}
	}
	return true
}

// validLog returns the log that the store writes for a workload without checkpoints.
var validLog = sync.OnceValue(func() []byte {
	memory := newMemoryFileSystem(nil)
	store, err := openOn(memory, "d")
	if err != nil {
		panic(err)
	}
	if err := store.SetCompression(20, 5); err != nil {
		panic(err)
	}
	dictionary := bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog "), 40)
	if err := store.Update(func(transaction *Transaction) error {
		transaction.Put([]byte("early"), dictionary)
		transaction.PutWithExpiry([]byte("early expiring"), dictionary, 9000)
		return nil
	}); err != nil {
		panic(err)
	}
	if err := store.Update(func(transaction *Transaction) error { return transaction.SetCompressionDictionary(1, dictionary) }); err != nil {
		panic(err)
	}
	for _, workloadStep := range workload(7) {
		if workloadStep.name == "commit" {
			if err := commitStep(store, workloadStep); err != nil && err != errCondition {
				panic(err)
			}
		}
	}
	return memory.volatile()["00000000.log"]
})

// replayed opens the store on one log and checks it against the reference. It requires an allocation near the log's
// size, an open error exactly for damage or a named dictionary that the last state lacks, and then a read error,
// which it returns, exactly for a value that fails to read, and otherwise the contents of the valid records.
func replayed(t *testing.T, log []byte) (map[string]string, error) {
	states, _, opens := referenceStates(log)
	expected := states[len(states)-1]
	for number := range expected.named {
		if _, held := expected.held["\x00"+number]; !held {
			opens = false
		}
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	store, err := openOn(newMemoryFileSystem(withLog(log)), "d")
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 64<<20+16*uint64(len(log)) {
		t.Fatalf("open allocated %d bytes for a log of %d bytes", allocated, len(log))
	}
	if err != nil {
		if opens {
			t.Fatalf("open returned %v for a log that is whole after its %d valid records and holds their dictionaries", err, len(states)-1)
		}
		return nil, err
	}
	if !opens {
		t.Fatalf("open accepted a log that is damaged after %d valid records or lacks a dictionary of theirs", len(states)-1)
	}
	found, err := contents(store)
	if len(expected.values) < len(expected.held) {
		if err == nil {
			t.Fatalf("the store read every value of %d valid records that hold a value that fails to read", len(states)-1)
		}
		return nil, err
	}
	if err != nil {
		t.Fatalf("read after open: %v", err)
	}
	if !maps.Equal(found, expected.values) {
		t.Fatalf("the store holds %s and the %d records that verify hold %s", short(found), len(states)-1, short(expected.values))
	}
	return found, nil
}

// FuzzReplay gives the store arbitrary bytes as its log.
func FuzzReplay(f *testing.F) {
	valid := validLog()
	f.Add(valid)
	f.Add(valid[:len(valid)/2])
	f.Add([]byte{})
	f.Add(make([]byte, 64))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 1, 2, 3, 4, 5})
	f.Add(append([]byte{0x7f, 0xff, 0xff, 0xff, 0x80, 0, 0, 0}, valid[8:200]...))
	f.Fuzz(func(t *testing.T, log []byte) { replayed(t, log) })
}

// TestHugeLength gives the store a header that states a payload of 4 GiB less one byte.
func TestHugeLength(t *testing.T) {
	replayed(t, []byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 5, 6, 7, 8, 9, 10, 11})
}

// TestWorkloadLogHoldsEachTypeOfPut requires raw and compressed puts, each with and without an expiry, in the log that
// the fuzz targets start from, and compressed puts under the dictionary that the log stores first.
func TestWorkloadLogHoldsEachTypeOfPut(t *testing.T) {
	log := validLog()
	raw, compressed, named, unnamed, rawExpiring, compressedExpiring := 0, 0, 0, 0, 0, 0
	_, err := readRecords(bytes.NewReader(log), 0, 0, int64(len(log)), func(record logRecord) error {
		for _, currentChange := range record.changes {
			switch {
			case currentChange.isDelete:
			case currentChange.storedBytes != nil:
				if compressed++; currentChange.hasExpiry {
					compressedExpiring++
				}
				if binary.BigEndian.Uint32(currentChange.storedBytes) == 1 {
					named++
				} else {
					unnamed++
				}
			default:
				if raw++; currentChange.hasExpiry {
					rawExpiring++
				}
			}
		}
		return nil
	})
	if err != nil || raw == rawExpiring || named == 0 || unnamed == 0 || rawExpiring == 0 || compressed == compressedExpiring || compressedExpiring == 0 {
		t.Errorf("the log holds %d raw puts, %d of them with an expiry, %d compressed puts, %d of them with one, %d under the dictionary, and %d under none, %v", raw, rawExpiring, compressed, compressedExpiring, named, unnamed, err)
	}
}

// FuzzReplayArbitraryPayloads gives the store records whose headers verify and whose payloads are arbitrary.
// The fuzzer's bytes are a sequence of payloads, each after one byte that holds its length.
func FuzzReplayArbitraryPayloads(f *testing.F) {
	// prefixed returns the fuzzer's bytes for the payloads of commits, each of which holds under 256 bytes.
	prefixed := func(commits ...[]change) (prefixedPayloads []byte) {
		for i, changes := range commits {
			record := encodeRecord(uint64(i+1), changes, 0)
			prefixedPayloads = append(append(prefixedPayloads, byte(len(record)-headerBytes)), record[headerBytes:]...)
		}
		return prefixedPayloads
	}
	valid := prefixed([]change{{key: "k", value: []byte("v"), version: 1}}, []change{{key: "k", isDelete: true}, {key: "l", value: nil, version: 2}})
	f.Add(valid)
	f.Add(append(valid, 0))
	f.Add(prefixed([]change{{key: "k", value: []byte("v"), version: 1, expiry: 9, hasExpiry: true}, {key: "l", storedBytes: storedFrom([]byte("v")), version: 1, expiry: 7, hasExpiry: true}}, []change{{key: "k", value: nil, version: 2}}))
	f.Add([]byte{14, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 'k'})
	f.Add([]byte{0, 1, 2, 5, 1, 0, 0, 0, 9})
	// Each of the next six logs holds value, a compressed put that names the dictionary 7. The log lacks that dictionary,
	// stores it later, deletes it, replaces it, or holds it as a compressed put. The two logs after them hold stored bytes
	// that fail to inflate, and the second of those is the fuzzer's input, which names a dictionary that it lacks.
	dictionary := change{key: dictionaryKey(7), value: compressible(100), version: 1}
	stored := bytes.NewBuffer([]byte{0, 0, 0, 7})
	deflater, _ := flate.NewWriterDict(stored, flate.BestCompression, dictionary.value)
	deflater.Write(dictionary.value)
	deflater.Close()
	value := []change{{key: "a", storedBytes: stored.Bytes(), version: 1}}
	f.Add(prefixed(value))
	f.Add(prefixed(value, []change{{key: "a", isDelete: true}}))
	f.Add(prefixed(value, []change{dictionary}))
	f.Add(prefixed([]change{dictionary}, value, []change{{key: dictionary.key, isDelete: true}}))
	f.Add(prefixed([]change{dictionary}, value, []change{{key: dictionary.key, value: bytes.ToUpper(dictionary.value), version: 3}}))
	f.Add(prefixed([]change{{key: dictionary.key, storedBytes: storedFrom(dictionary.value), version: 1}}, value))
	f.Add(prefixed([]change{{key: "a", storedBytes: []byte{0, 0, 0, 0, 0xff}, version: 1}}))
	f.Add([]byte("000000000\x02\x00\x00\x00\x0000000000\x00\x00\x00\x100000000000000000"))
	f.Fuzz(func(t *testing.T, prefixedPayloads []byte) {
		var log []byte
		chainedChecksum := uint32(0)
		for len(prefixedPayloads) > 0 {
			length := min(int(prefixedPayloads[0]), len(prefixedPayloads)-1)
			payload := prefixedPayloads[1 : 1+length]
			prefixedPayloads = prefixedPayloads[1+length:]
			chainedChecksum = crc32.Update(chainedChecksum, castagnoli, payload)
			log = binary.BigEndian.AppendUint32(log, uint32(length))
			log = binary.BigEndian.AppendUint32(log, ^uint32(length))
			log = append(binary.BigEndian.AppendUint32(log, chainedChecksum), payload...)
		}
		replayed(t, log)
	})
}
