package store

import (
	"bytes"
	"encoding/binary"
)

// expiryKey returns the key of an entry of the tree of expiries, whose order is that of the expiries.
func expiryKey(expiry uint64, key string) string {
	return string(append(binary.BigEndian.AppendUint64(make([]byte, 0, 8+len(key)), expiry), key...))
}

// PutWithExpiry sets a key's value in the commit with an expiry, in milliseconds since the Unix epoch.
func (transaction *Transaction) PutWithExpiry(key, value []byte, expiry uint64) {
	transaction.stage(change{key: string(key), value: bytes.Clone(value), version: transaction.sequence, expiry: expiry, hasExpiry: true})
}
