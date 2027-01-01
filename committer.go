package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/varuniyer/Diskey/caps"
	"github.com/varuniyer/Diskey/store"
)

// groupBytes is the size of collected requests at which the committer stops collecting for one commit.
const groupBytes = 16 << 20

// returnedBytes is the size of the previous values that the replies of one commit hold at most.
const returnedBytes = 16 << 20

// A write is a request that changes the store, from a connection of a credential. An
// administrative write names stored keys.
type write struct {
	request request
	from    *credential
	reply   []byte
}

// A submission is the writes that one connection queued, which the committer puts into one commit
// in their order. The committer closes done once each write holds its reply.
type submission struct {
	writes []*write
	size   int
	done   chan struct{}
}

// expiryRetry is how long the server leaves expired keys in place after a failure.
const expiryRetry = time.Minute

// roundedUpMilliseconds returns an instant in milliseconds since the Unix epoch. A time to live that is added to the
// rounded instant ends no earlier than asked.
func roundedUpMilliseconds(now time.Time) uint64 {
	return uint64(now.Add(time.Millisecond - 1).UnixMilli())
}

// commitGroups runs without end. It collects submissions for store.GroupCommitWait from the first one, or
// until they hold groupBytes, and commits them together, so their writes share the commit's syncs. Each commit
// deletes expired keys before its writes, and an expiry starts a commit when no write does.
func (server *server) commitGroups() {
	expiryTimer := time.NewTimer(0)
	var expiryResumesAt time.Time
	for {
		var group []*submission
		size := 0
		select {
		case first := <-server.pending:
			group, size = append(group, first), first.size
		case <-expiryTimer.C:
		}
		timer := time.NewTimer(store.GroupCommitWait)
	collect:
		for size < server.limits.groupBytes {
			select {
			case next := <-server.pending:
				group = append(group, next)
				size += next.size
			case <-timer.C:
				break collect
			}
		}
		timer.Stop()
		// Every lease of the group takes its expiry from this one reading of the clock.
		now := server.limits.clock()
		nowMilliseconds, isExpiring := uint64(now.UnixMilli()), !now.Before(expiryResumesAt)
		expired, returned := 0, 0
		var expiryErr error
		err := server.store.Update(func(transaction *store.Transaction) error {
			if isExpiring {
				expired, expiryErr = transaction.Expire(nowMilliseconds, deletedKeysPerCommit)
			}
			isFirst := expired == 0
			for _, submitted := range group {
				for _, queued := range submitted.writes {
					// Each write takes a sequence number of its own, so a version names one write's value. The deletes
					// of the expired keys share one number, which precedes the writes' numbers.
					if !isFirst {
						transaction.Advance()
					}
					isFirst = false
					queued.reply = apply(transaction, queued, now, &returned, server.limits.returnedBytes)
				}
			}
			if server.limits.failCommit != nil && server.limits.failCommit() {
				return errors.New("a test makes the commit fail")
			}
			return nil
		})
		if err != nil {
			server.metrics.commitFailures.Add(1)
			log.Print("A commit failed: ", err)
		} else if len(group) > 0 || expired > 0 {
			server.metrics.commits.Add(1)
			server.metrics.expiredKeys.Add(uint64(expired))
		}
		for _, submitted := range group {
			if err != nil {
				for _, queued := range submitted.writes {
					queued.reply = []byte{statusFailed}
				}
			}
			close(submitted.done)
		}
		if checkpointErr := server.store.CheckpointIfDue(); checkpointErr != nil {
			log.Print("A checkpoint failed: ", checkpointErr)
		}
		var nextExpiry uint64
		var found bool
		if err == nil && expiryErr == nil && isExpiring {
			nextExpiry, found, expiryErr = server.store.NextExpiry()
		}
		if expiryErr != nil {
			log.Print("The expired keys stay for now: ", expiryErr)
		}
		if err != nil || expiryErr != nil {
			expiryResumesAt = now.Add(expiryRetry)
		}
		switch {
		case now.Before(expiryResumesAt):
			expiryTimer.Reset(expiryResumesAt.Sub(now))
		case !found:
			expiryTimer.Stop()
		case nextExpiry <= nowMilliseconds:
			expiryTimer.Reset(0)
		default:
			// The bound of a minute keeps a distant expiry inside the range of a Duration.
			expiryTimer.Reset(time.Duration(min(max(nextExpiry-nowMilliseconds, 100), 60_000)) * time.Millisecond)
		}
	}
}

// apply stages one write in the commit and returns its reply. A write that the store refuses
// leaves the commit as it was before the write. returned counts the previous values' bytes that the commit's replies hold, and the commit may return returnedBytes of them.
func apply(transaction *store.Transaction, queued *write, now time.Time, returned *int, returnedBytes int) []byte {
	if queued.from.revoked.Load() {
		return []byte{statusForbidden}
	}
	incomingRequest, stored := &queued.request, queued.from.stored
	committed := binary.BigEndian.AppendUint64([]byte{statusOK}, transaction.Sequence())
	switch incomingRequest.operation {
	case operationPut, operationSetCredential:
		transaction.Put(stored(incomingRequest.key), incomingRequest.value)
	case operationSetCompressionDictionary:
		if err := transaction.SetCompressionDictionary(incomingRequest.number, incomingRequest.dictionary); err != nil {
			return refusal(err)
		}
	case operationDelete, operationDeleteCredential:
		transaction.Delete(stored(incomingRequest.key))
	case operationPutReturningPrevious, operationDeleteReturningPrevious:
		previous, version, found, err := transaction.Get(stored(incomingRequest.key))
		if err != nil {
			return refusal(err)
		}
		if *returned > 0 && *returned+len(previous) > returnedBytes {
			return append([]byte{statusInvalid}, "The commit's earlier writes return as many previous bytes as one commit may, so send this write again."...)
		}
		*returned += len(previous)
		if incomingRequest.operation == operationPutReturningPrevious {
			transaction.Put(stored(incomingRequest.key), incomingRequest.value)
		} else {
			transaction.Delete(stored(incomingRequest.key))
		}
		committed = append(committed, asByte(found))
		if found {
			committed = appendBytes(binary.BigEndian.AppendUint64(committed, version), previous)
		}
		return committed
	case operationRangeDelete, operationDeleteProjectKeys:
		selected, limit := store.Range{Prefix: projectPrefix(string(incomingRequest.key))}, deletedKeysPerCommit
		if incomingRequest.operation == operationRangeDelete {
			selected, limit = store.Range{HasEnd: true}, int(min(incomingRequest.limit, maxRangeDeleteKeys))
			selected.Start, selected.End = queued.from.storedRange(incomingRequest.key, incomingRequest.end)
		}
		deleted, last, more := transaction.DeleteRange(selected, limit)
		reply := append(binary.BigEndian.AppendUint64(committed, uint64(deleted)), asByte(more))
		if incomingRequest.operation == operationRangeDelete {
			// A project's client names its keys without the prefix.
			reply = appendBytes(reply, last[min(len(queued.from.prefix), len(last)):])
		}
		return reply
	case operationLease:
		expiry, taken, err := transaction.Lease(stored(incomingRequest.key), incomingRequest.value, time.Duration(incomingRequest.milliseconds)*time.Millisecond, now)
		if err != nil {
			return refusal(err)
		}
		status := byte(statusRefused)
		if taken {
			status = statusOK
		}
		return binary.BigEndian.AppendUint64([]byte{status}, uint64(expiry.UnixNano()))
	case operationTransaction:
		conditions := make([]store.Condition, len(incomingRequest.conditions))
		ranges := 0
		for i, required := range incomingRequest.conditions {
			if !required.onRange {
				conditions[i] = store.Condition{Key: stored(required.key), Absent: required.absent, Version: required.version, OnValue: required.onValue, Value: required.value}
				continue
			}
			ranges++
			conditions[i] = store.Condition{OnRange: true, HasEnd: true, Since: required.since}
			conditions[i].Key, conditions[i].End = queued.from.storedRange(required.key, required.end)
		}
		if ranges > caps.RangeConditions || len(conditions)-ranges > caps.KeyConditions {
			return append([]byte{statusInvalid}, fmt.Sprintf("A transaction names at most %d range conditions and %d key conditions.", caps.RangeConditions, caps.KeyConditions)...)
		}
		var sums []byte
		applied, err := transaction.Batch(conditions, func() error {
			for _, change := range incomingRequest.effects {
				switch change.operation {
				case effectPut:
					transaction.Put(stored(change.key), change.value)
				case effectPutWithTTL:
					transaction.PutWithExpiry(stored(change.key), change.value, roundedUpMilliseconds(now)+change.ttlMilliseconds)
				case effectDelete:
					transaction.Delete(stored(change.key))
				case effectAdd:
					sum, err := transaction.Add(stored(change.key), change.amount)
					if err != nil {
						return err
					}
					sums = binary.BigEndian.AppendUint64(sums, uint64(sum))
				}
			}
			return nil
		})
		if err != nil {
			return refusal(err)
		}
		if !applied {
			return []byte{statusRefused}
		}
		return append(binary.BigEndian.AppendUint32(committed, uint32(len(sums)/8)), sums...)
	}
	return committed
}

// refusal returns the reply to a request whose store call returned an error. The reply's text is
// a sentence of the server's own, because the store's errors name stored keys, which hold a
// project's prefix.
func refusal(err error) []byte {
	if errors.Is(err, store.ErrSnapshotEnded) {
		return append([]byte{statusInvalid}, "The connection's snapshot ended, so release it or hold another."...)
	}
	if errors.Is(err, store.ErrCounter) {
		return append([]byte{statusInvalid}, "A counter holds a decimal 64-bit integer, and its sum stays in that range."...)
	}
	if errors.Is(err, store.ErrFutureSequence) {
		return append([]byte{statusInvalid}, "A range condition names a sequence number after the store's last commit."...)
	}
	if errors.Is(err, store.ErrScanLimit) {
		return append([]byte{statusInvalid}, "The range conditions of a transaction cover more keys than the store scans for one request."...)
	}
	if errors.Is(err, store.ErrDictionary) {
		return append([]byte{statusInvalid}, "The dictionary's number or size breaks the rules of the log format's dictionaries."...)
	}
	if errors.Is(err, store.ErrLease) {
		return append([]byte{statusInvalid}, "The key holds a value that is shorter than a lease."...)
	}
	log.Print("A request failed: ", err)
	return []byte{statusFailed}
}
