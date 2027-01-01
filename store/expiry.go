package store

import (
	"bytes"
	"encoding/binary"
	"iter"
)

// expiryKey returns the key of an entry of the tree of expiries, whose order is that of the expiries.
func expiryKey(expiry uint64, key string) string {
	return string(append(binary.BigEndian.AppendUint64(make([]byte, 0, 8+len(key)), expiry), key...))
}

// parseExpiryKey returns the expiry and the key that expiryKey joined.
func parseExpiryKey(entryKey string) (expiry uint64, key string) {
	return binary.BigEndian.Uint64([]byte(entryKey[:8])), entryKey[8:]
}

// PutWithExpiry sets a key's value in the commit with an expiry, in milliseconds since the Unix epoch.
func (transaction *Transaction) PutWithExpiry(key, value []byte, expiry uint64) {
	transaction.stage(change{key: string(key), value: bytes.Clone(value), version: transaction.sequence, expiry: expiry, hasExpiry: true})
}

// unreadEntries yields the entries by expiry that no commit has read, from the tree of expiries and the changes that it
// lacks. A later change of a key leaves the tree's entry there until a checkpoint. The caller holds writing.
func (store *Store) unreadEntries() iter.Seq2[string, item] {
	return snapshot{pages: store.pages, root: store.root.Expiries, delta: store.deltaExpiries, frozen: store.frozenExpiries}.ascend(store.firstUnreadEntry, "", false, false)
}

// Expire runs before a commit's other changes. It deletes the keys whose expiry is at or before now, in milliseconds
// since the Unix epoch, and returns their number. It reads at most limit entries, from the first that no commit has read.
// After an error, which a damaged page causes, the commit may go on with the deletes so far.
func (transaction *Transaction) Expire(now uint64, limit int) (deleted int, err error) {
	defer guard(&err)
	store := transaction.store
	read := 0
	for entryKey := range store.unreadEntries() {
		expiry, key := parseExpiryKey(entryKey)
		if read >= limit || expiry > now {
			break
		}
		read++
		transaction.firstUnreadEntry = entryKey + "\x00"
		// The tree of expiries agrees with the keys' tree, so a key that no later change holds has the entry's expiry.
		if changed, found := store.current().findChange(key); !found || changed.hasExpiry && changed.expiry == expiry {
			transaction.Delete([]byte(key))
			deleted++
		}
	}
	return deleted, nil
}

// NextExpiry returns the earliest expiry among the entries that no commit has read, and false when none is left. A
// later change may have replaced that expiry, and Expire then deletes nothing for it.
func (store *Store) NextExpiry() (expiry uint64, found bool, err error) {
	store.writing.Lock()
	defer store.writing.Unlock()
	defer guard(&err)
	for entryKey := range store.unreadEntries() {
		expiry, _ = parseExpiryKey(entryKey)
		return expiry, true, nil
	}
	return 0, false, nil
}
