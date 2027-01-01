package store

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"time"
)

// GroupCommitWait is how long a committer that shares one commit among concurrent writers collects writes after the first.
const GroupCommitWait = 2 * time.Millisecond

// A Transaction collects the changes of one commit and reads them back. latest maps each changed key
// to the place of its last change. changedKeys holds the same keys in order once a range check needs them.
// firstUnreadEntry is where the entries by expiry start that no commit has read. The store takes it with the commit.
type Transaction struct {
	store            *Store
	sequence         uint64
	changes          []change
	latest           map[string]int
	changedKeys      *index
	firstUnreadEntry string
}

// Get returns what Reader.Get returns once the transaction's changes so far are committed.
func (transaction *Transaction) Get(key []byte) (value []byte, version uint64, found bool, err error) {
	if at, changed := transaction.latest[string(key)]; changed {
		return transaction.changes[at].value, transaction.changes[at].version, !transaction.changes[at].isDelete, nil
	}
	return Reader{transaction.store.current()}.Get(key)
}

// Version returns the version of a key once the transaction's changes so far are committed, and whether the key is
// found, without reading its value.
func (transaction *Transaction) Version(key []byte) (version uint64, found bool) {
	held, found := transaction.find(string(key))
	return held.version, found
}

// find returns a key's item in the commit so far. The item of the commit's own change holds the version and the expiry
// alone.
func (transaction *Transaction) find(key string) (item, bool) {
	if at, changed := transaction.latest[key]; changed {
		latest := transaction.changes[at]
		return item{version: latest.version, expiry: latest.expiry, hasExpiry: latest.hasExpiry}, !latest.isDelete
	}
	return transaction.store.find(key)
}

// Sequence returns the commit's last sequence number, which is the version of each key that it
// puts next.
func (transaction *Transaction) Sequence() uint64 { return transaction.sequence }

// Advance gives the commit the next sequence number too, so a caller that puts one key twice in
// a commit gives each put a version of its own.
func (transaction *Transaction) Advance() { transaction.sequence++ }

func (transaction *Transaction) stage(added change) {
	transaction.latest[added.key] = len(transaction.changes)
	if transaction.changedKeys != nil {
		transaction.changedKeys.set(added.key, item{})
	}
	transaction.changes = append(transaction.changes, added)
}

// Put sets a key's value in the commit and leaves the key without an expiry.
func (transaction *Transaction) Put(key, value []byte) {
	transaction.stage(change{key: string(key), value: bytes.Clone(value), version: transaction.sequence})
}

// Delete removes a key in the commit.
func (transaction *Transaction) Delete(key []byte) {
	transaction.stage(change{key: string(key), isDelete: true})
}

// Update runs write and commits its changes as one record that starts at the next sequence number. The
// record and its marker are synced when Update returns nil. An error from write commits nothing.
func (store *Store) Update(write func(*Transaction) error) (err error) {
	if store.due(2) {
		if err := store.Checkpoint(); err != nil {
			return err
		}
	}
	store.writing.Lock()
	defer store.writing.Unlock()
	defer guard(&err)
	if store.failed != nil {
		return store.failed
	}
	transaction := &Transaction{store: store, sequence: store.sequence + 1, latest: map[string]int{}, firstUnreadEntry: store.firstUnreadEntry}
	if err := write(transaction); err != nil {
		return err
	}
	if len(transaction.changes) == 0 {
		store.firstUnreadEntry = transaction.firstUnreadEntry
		return nil
	}
	storedChanges, err := store.compressChanges(transaction.changes)
	if err != nil {
		return err
	}
	encoded := encodeRecord(transaction.sequence, storedChanges, store.chainedChecksum)
	if len(encoded)-headerBytes > math.MaxUint32 {
		return errors.New("the commit is larger than a record's length can state")
	}
	// A failed write or sync leaves the log's end unknown, so the store refuses every later commit.
	if _, err := store.log.Write(encoded); err != nil {
		store.failed = err
		return err
	}
	if err := store.log.Sync(); err != nil {
		store.failed = err
		return err
	}
	chainedChecksum := binary.BigEndian.Uint32(encoded[8:])
	if _, err := store.log.Write(encodeMarker(chainedChecksum)); err != nil {
		store.failed = err
		return err
	}
	if err := store.log.Sync(); err != nil {
		store.failed = err
		return err
	}
	delta := store.delta.clone()
	store.firstUnreadEntry = transaction.firstUnreadEntry
	store.applyChanges(delta, storedChanges)
	store.reading.Lock()
	store.delta, store.size, store.chainedChecksum, store.sequence = delta, store.size+int64(len(encoded))+headerBytes, chainedChecksum, transaction.sequence
	store.reading.Unlock()
	store.deleted.record(transaction.changes, transaction.sequence)
	return nil
}
