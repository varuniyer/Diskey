package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/varuniyer/Diskey/caps"
	"github.com/varuniyer/Diskey/client"
)

// A clientFixture is a server with the projects one and two, and a connection that is logged in as one.
type clientFixture struct {
	t                    *testing.T
	dial                 dialer
	address, certificate string
	one                  clientUnderTest
}

func newClientFixture(t *testing.T, dial dialer) clientFixture {
	t.Helper()
	directory := t.TempDir()
	serverTLS, _ := newCertificate(t, directory)
	_, address := startServer(t, serverTLS, keepLimits)
	fixture := clientFixture{t: t, dial: dial, address: address, certificate: filepath.Join(directory, "certificate.pem")}
	admin := fixture.loginAs("admin", adminPassword)
	for _, name := range []string{"one", "two"} {
		if err := admin.SetCredential(name, "the password of "+name); err != nil {
			t.Fatal(err)
		}
	}
	fixture.one = fixture.loginAs("one", "the password of one")
	return fixture
}

func (fixture clientFixture) loginAs(name, password string) clientUnderTest {
	fixture.t.Helper()
	return mustDial(fixture.t, fixture.dial, fixture.address, fixture.certificate, name, password)
}

// forEachClientFixture runs the scenario once for each client, each with a server of its own.
func forEachClientFixture(t *testing.T, scenario func(t *testing.T, fixture clientFixture)) {
	forEachClient(t, func(t *testing.T, dial dialer) { scenario(t, newClientFixture(t, dial)) })
}

func must[Value any](value Value, err error) func(*testing.T) Value {
	return func(t *testing.T) Value {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

// expectEqual requires equal values, where an empty slice and a nil one in an Entry's Value differ.
func expectEqual(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %.300v, and want %.300v", got, want)
	}
}

func expectStatus(t *testing.T, err error, status byte) {
	t.Helper()
	var answered *client.ServerError
	if !errors.As(err, &answered) || answered.Status != status {
		t.Fatalf("got the error %v, and want the status %d", err, status)
	}
}

func drain(t *testing.T, source readingClient, call scanCall) []client.Entry {
	t.Helper()
	return must(source.open(t, call)(0))(t)
}

func expectEntries(t *testing.T, got []client.Entry, want []client.Entry) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b client.Entry) bool { return reflect.DeepEqual(a, b) }) {
		t.Fatalf("got %d entries %.300v, and want %d entries %.300v", len(got), got, len(want), want)
	}
}

func expectKeys(t *testing.T, entries []client.Entry, want ...string) {
	t.Helper()
	var keys []string
	for _, entry := range entries {
		keys = append(keys, string(entry.Key))
	}
	expectEqual(t, keys, want)
}

func putEach(t *testing.T, writer clientUnderTest, value []byte, keys ...string) []client.Entry {
	t.Helper()
	pairs := make([]client.Pair, len(keys))
	for i, key := range keys {
		pairs[i] = client.Pair{Key: []byte(key), Value: value}
	}
	versions := must(writer.PutMany(pairs))(t)
	entries := make([]client.Entry, len(keys))
	for i, key := range keys {
		entries[i] = client.Entry{Key: []byte(key), Value: value, Version: versions[i], HasValue: true}
	}
	return entries
}

func reversed(entries []client.Entry) []client.Entry {
	backwards := slices.Clone(entries)
	slices.Reverse(backwards)
	return backwards
}

func prefixScan(prefix string, options client.ScanOptions) scanCall {
	return scanCall{from: []byte(prefix), options: options}
}

// endOf returns the end of a range, which is open above for an empty string.
func endOf(end string) *[]byte {
	if end == "" {
		return nil
	}
	return new([]byte(end))
}

func rangeScan(start, end string, options client.ScanOptions) scanCall {
	return scanCall{ranged: true, from: []byte(start), end: endOf(end), options: options}
}

// numbered returns the keys k00 and up.
func numbered(count int) []string {
	keys := make([]string, count)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%02d", i)
	}
	return keys
}

func TestClientsGetPutDelete(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, key := fixture.one, []byte("k")
		_, found, err := one.Get(key)
		expectEqual(t, []any{found, err}, []any{false, nil})
		_, found, err = one.Version(key)
		expectEqual(t, []any{found, err}, []any{false, nil})
		first := must(one.Put(key, []byte("v")))(t)
		entry, found, err := one.Get(key)
		expectEqual(t, []any{entry, found, err}, []any{client.Entry{Key: key, Value: []byte("v"), Version: first, HasValue: true}, true, nil})
		version, found, err := one.Version(key)
		expectEqual(t, []any{version, found, err}, []any{first, true, nil})
		entry, _, err = one.GetIfVersionDiffers(key, first)
		expectEqual(t, []any{entry, err}, []any{client.Entry{Key: key, Version: first}, nil})
		second := must(one.Put(key, []byte{}))(t)
		expectEqual(t, second, first+1)
		entry, _, err = one.GetIfVersionDiffers(key, first)
		expectEqual(t, []any{entry, err}, []any{client.Entry{Key: key, Value: []byte{}, Version: second, HasValue: true}, nil})
		_, found, err = one.GetIfVersionDiffers([]byte("absent"), first)
		expectEqual(t, []any{found, err}, []any{false, nil})
		expectEqual(t, must(one.Delete(key))(t), second+1)
		_, found, err = one.Get(key)
		expectEqual(t, []any{found, err}, []any{false, nil})
	})
}

func TestClientsMultiGetAndScanAcrossPages(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, megabyte, keys := fixture.one, bytes.Repeat([]byte("v"), 1<<20), numbered(20)
		expected := putEach(t, one, megabyte, keys...)
		for i := range expected {
			expectEqual(t, expected[i].Version, expected[0].Version+uint64(i))
		}
		wanted := [][]byte{}
		var found []*client.Entry
		for i := range expected {
			wanted, found = append(wanted, expected[i].Key), append(found, &expected[i])
		}
		expectEqual(t, must(one.MultiGet(append(wanted, []byte("absent"))))(t), append(found, nil))
		expectEqual(t, len(must(one.MultiGet(nil))(t)), 0)
		expectEntries(t, drain(t, one, prefixScan("", client.ScanOptions{})), expected)
		expectEntries(t, drain(t, one, prefixScan("", client.ScanOptions{Reverse: true})), reversed(expected))
		expectEntries(t, drain(t, one, prefixScan("k1", client.ScanOptions{Limit: new(uint32(3))})), expected[10:13])
		expectEntries(t, drain(t, one, prefixScan("k1", client.ScanOptions{Reverse: true, Limit: new(uint32(11))})), reversed(expected[10:]))
		var bare []client.Entry
		for _, entry := range expected {
			bare = append(bare, client.Entry{Key: entry.Key, Version: entry.Version})
		}
		expectEntries(t, drain(t, one, prefixScan("", client.ScanOptions{KeysOnly: true})), bare)
		expectEntries(t, drain(t, one, prefixScan("x", client.ScanOptions{})), nil)
	})
}

func TestClientsRangeScan(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, megabyte := fixture.one, bytes.Repeat([]byte("v"), 1<<20)
		expected := putEach(t, one, megabyte, append(numbered(20), "\xff", "\xff\xff")...)
		expectEntries(t, drain(t, one, rangeScan("", "", client.ScanOptions{})), expected)
		expectEntries(t, drain(t, one, rangeScan("k05", "k08", client.ScanOptions{})), expected[5:8])
		expectEntries(t, drain(t, one, rangeScan("k18", "", client.ScanOptions{})), expected[18:])
		expectEntries(t, drain(t, one, rangeScan("k18", "", client.ScanOptions{Reverse: true})), reversed(expected[18:]))
		expectEntries(t, drain(t, one, rangeScan("k05", "k08", client.ScanOptions{Reverse: true})), reversed(expected[5:8]))
		expectEntries(t, drain(t, one, rangeScan("k05", "k15", client.ScanOptions{Limit: new(uint32(3))})), expected[5:8])
		expectEntries(t, drain(t, one, rangeScan("k08", "k05", client.ScanOptions{})), nil)
		expectEntries(t, drain(t, one, rangeScan("k05", "k05", client.ScanOptions{})), nil)
		expectEntries(t, drain(t, one, rangeScan("\xff", "", client.ScanOptions{})), expected[20:])
		expectEntries(t, must(one.open(t, rangeScan("k19", "\xff\xff", client.ScanOptions{KeysOnly: true}))(2))(t), []client.Entry{
			{Key: []byte("k19"), Version: expected[19].Version}, {Key: []byte("\xff"), Version: expected[20].Version}})
		for _, prefix := range []string{"k1", "k", "\xff", "", "k1\xff"} {
			ranged := scanCall{ranged: true, from: []byte(prefix), end: client.PrefixEnd([]byte(prefix))}
			expectEntries(t, drain(t, one, ranged), drain(t, one, prefixScan(prefix, client.ScanOptions{})))
		}
		for prefix, end := range map[string]string{"a": "b", "a\xff": "b", "a\ufffd": "a\ufffe", "\xff": "", "": ""} {
			expectEqual(t, client.PrefixEnd([]byte(prefix)), endOf(end))
		}
		expectEntries(t, drain(t, one, rangeScan("", "", client.ScanOptions{Limit: new(uint32(0))})), nil)
	})
}

func TestClientsDeleteRange(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, keys := fixture.one, numbered(25)
		deleteRange := func(start, end string, limit *uint32) uint64 {
			return must(one.DeleteRange([]byte(start), endOf(end), limit))(t)
		}
		everything := prefixScan("", client.ScanOptions{})
		putEach(t, one, []byte{}, keys...)
		expectEqual(t, deleteRange("k20", "k10", nil), uint64(0))
		expectEqual(t, deleteRange("k05", "k10", new(uint32(2))), uint64(5))
		expectKeys(t, drain(t, one, everything), slices.Concat(keys[:5], keys[10:])...)
		expectEqual(t, deleteRange("k15", "", new(uint32(4))), uint64(10))
		expectKeys(t, drain(t, one, everything), slices.Concat(keys[:5], keys[10:15])...)
		expectEqual(t, deleteRange("", "", nil), uint64(10))
		expectEntries(t, drain(t, one, everything), nil)
		expectEqual(t, deleteRange("", "", nil), uint64(0))
		if _, err := one.DeleteRange(nil, nil, new(uint32(0))); err == nil {
			t.Fatal("a range delete with the limit 0 passed")
		}
		putEach(t, one, []byte{}, "", "\x00", "a", "a\x00", "a\x00\x00", "b")
		expectEqual(t, deleteRange("", "", new(uint32(1))), uint64(6))
		expectEntries(t, drain(t, one, everything), nil)
	})
}

func TestClientsRangeDeleteStaysInItsProject(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		putEach(t, fixture.one, []byte{}, "a", "\xff")
		two := fixture.loginAs("two", "the password of two")
		putEach(t, two, []byte{}, "a", "\xff")
		expectEqual(t, must(two.DeleteRange(nil, nil, nil))(t), uint64(2))
		expectKeys(t, drain(t, fixture.one, rangeScan("", "", client.ScanOptions{})), "a", "\xff")
		expectEqual(t, must(fixture.one.DeleteRange([]byte("\xff"), nil, nil))(t), uint64(1))
	})
}

func TestClientsCounts(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one := fixture.one
		putEach(t, one, []byte{}, "a/1", "a/2", "b/1", "c")
		expectEqual(t, must(one.Count(nil))(t), uint64(4))
		expectEqual(t, must(one.Count([]byte("a/")))(t), uint64(2))
		expectEqual(t, must(one.CountByDelimiter(nil, '/'))(t),
			[]client.Group{{Key: []byte("a/"), Count: 2}, {Key: []byte("b/"), Count: 1}, {Key: []byte("c"), Count: 1}})
		expectEqual(t, must(one.CountByLength(nil, 1))(t),
			[]client.Group{{Key: []byte("a"), Count: 2}, {Key: []byte("b"), Count: 1}, {Key: []byte("c"), Count: 1}})
	})
}

func TestClientsTransaction(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, k, n := fixture.one, []byte("k"), []byte("n")
		first := must(one.Put(k, []byte("v")))(t)
		for _, failing := range []client.Condition{client.AtVersion{Key: k, Version: first + 1}, client.Absent{Key: k}} {
			_, applied, err := one.Transaction([]client.Condition{failing}, []client.Effect{client.Delete{Key: k}})
			expectEqual(t, []any{applied, err}, []any{false, nil})
		}
		result, applied, err := one.Transaction(
			[]client.Condition{client.AtVersion{Key: k, Version: first}, client.Absent{Key: n}},
			[]client.Effect{client.Put{Key: []byte("p"), Value: []byte("q")}, client.Delete{Key: k}, client.Add{Key: n, Amount: 5},
				client.Add{Key: n, Amount: -7}, client.Add{Key: []byte("m"), Amount: -(1 << 62)}})
		expectEqual(t, []any{result, applied, err}, []any{client.Result{Sequence: first + 1, Sums: []int64{5, -2, -(1 << 62)}}, true, nil})
		var pairs []string
		for _, entry := range drain(t, one, prefixScan("", client.ScanOptions{})) {
			pairs = append(pairs, string(entry.Key)+"="+string(entry.Value))
		}
		expectEqual(t, pairs, []string{"m=-4611686018427387904", "n=-2", "p=q"})
		_, _, err = one.Transaction(nil, []client.Effect{client.Put{Key: []byte("z")}, client.Add{Key: []byte("p"), Amount: 1}})
		expectStatus(t, err, statusInvalid)
		_, found, err := one.Get([]byte("z"))
		expectEqual(t, []any{found, err}, []any{false, nil})
	})
}

// transactIf sends a transaction with one condition and reports whether the server applied its effects.
func transactIf(t *testing.T, sender clientUnderTest, required client.Condition, effects ...client.Effect) bool {
	t.Helper()
	_, applied, err := sender.Transaction([]client.Condition{required}, effects)
	return must(applied, err)(t)
}

func TestClientsValueConditions(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, k := fixture.one, []byte("k")
		must(one.Put(k, []byte("one")))(t)
		remove := client.Delete{Key: k}
		expectEqual(t, transactIf(t, one, client.AtValue{Key: k, Value: []byte("two")}, remove), false)
		expectEqual(t, transactIf(t, one, client.AtValue{Key: k, Value: []byte("on")}, remove), false)
		expectEqual(t, transactIf(t, one, client.AtValue{Key: []byte("absent")}), false)
		expectEqual(t, transactIf(t, one, client.AtValue{Key: k, Value: []byte("one")}, client.Put{Key: k}), true)
		expectEqual(t, transactIf(t, one, client.AtValue{Key: k}, remove), true)
		_, found, err := one.Get(k)
		expectEqual(t, []any{found, err}, []any{false, nil})
	})
}

func TestClientsPreviousValues(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, k := fixture.one, []byte("k")
		first := must(one.PutReturningPrevious(k, []byte("one")))(t)
		expectEqual(t, first.Entry, (*client.Entry)(nil))
		second := must(one.PutReturningPrevious(k, []byte("two")))(t)
		expectEqual(t, second, client.Previous{Version: first.Version + 1,
			Entry: &client.Entry{Key: k, Value: []byte("one"), Version: first.Version, HasValue: true}})
		removed := must(one.DeleteReturningPrevious(k))(t)
		expectEqual(t, removed, client.Previous{Version: second.Version + 1,
			Entry: &client.Entry{Key: k, Value: []byte("two"), Version: second.Version, HasValue: true}})
		_, found, err := one.Get(k)
		expectEqual(t, []any{found, err}, []any{false, nil})
		expectEqual(t, must(one.DeleteReturningPrevious(k))(t).Entry, (*client.Entry)(nil))
		must(one.Put([]byte("empty"), []byte{}))(t)
		expectEqual(t, must(one.DeleteReturningPrevious([]byte("empty")))(t).Entry,
			&client.Entry{Key: []byte("empty"), Value: []byte{}, Version: removed.Version + 2, HasValue: true})
	})
}

func TestClientsReadSetAgainstTheServer(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, other := fixture.one, fixture.loginAs("one", "the password of one")
		checkEveryKindOfChangeRefuses(t, one, other)
		checkTheRetryLoop(t, one, other)
		putEach(t, one, []byte{}, "a", "k1", "k2")
		expectEqual(t, must(one.Sequence())(t), must(other.Sequence())(t))
		readSet := one.readSet(t)
		_, _, err := readSet.Get([]byte("a"))
		expectEqual(t, err, nil)
		must(other.Put([]byte("a"), []byte("changed")))(t)
		readSet.Put([]byte("out"), []byte{})
		expectEqual(t, errors.Is(readSet.Commit(false), client.ErrReadSetChanged), true)
		readSet = one.readSet(t)
		must(readSet.open(t, rangeScan("k", "l", client.ScanOptions{Limit: new(uint32(1))}))(0))(t)
		must(other.Put([]byte("k2"), []byte("outside the range that was read")))(t)
		readSet.Put([]byte("out"), []byte{})
		expectEqual(t, readSet.Commit(false), nil)
		over := slices.Repeat([]client.Condition{client.RangeCondition{Sequence: must(one.Sequence())(t)}}, caps.RangeConditions+1)
		_, _, err = one.Transaction(over, nil)
		expectStatus(t, err, statusInvalid)
		_, _, err = one.Transaction([]client.Condition{client.RangeCondition{Sequence: must(one.Sequence())(t) + 1}}, nil)
		expectStatus(t, err, statusInvalid)
	})
}

// TestClientsLock acquires, renews, and releases a lock with a transaction for each step, and retries a step whose reply
// was lost.
func TestClientsLock(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, lock, mine, yours := fixture.one, []byte("lock"), []byte("my token"), []byte("your token")
		acquire := func(token []byte, milliseconds uint64) bool {
			t.Helper()
			return transactIf(t, one, client.Absent{Key: lock}, client.PutWithTTL{Key: lock, Value: token, Milliseconds: milliseconds})
		}
		renew := func(token []byte, milliseconds uint64) bool {
			t.Helper()
			return transactIf(t, one, client.AtValue{Key: lock, Value: token}, client.PutWithTTL{Key: lock, Value: token, Milliseconds: milliseconds})
		}
		release := func(token []byte) bool {
			t.Helper()
			return transactIf(t, one, client.AtValue{Key: lock, Value: token}, client.Delete{Key: lock})
		}
		expectEqual(t, acquire(mine, 60_000), true)
		expectEqual(t, acquire(yours, 60_000), false)
		expectEqual(t, renew(yours, 60_000), false)
		expectEqual(t, release(yours), false)
		// A client that lost the reply of its acquisition sends it again, and then renews.
		expectEqual(t, acquire(mine, 60_000), false)
		expectEqual(t, renew(mine, 120_000), true)
		remaining, found, err := one.RemainingTTL(lock)
		if err != nil || !found || remaining.Milliseconds == nil || *remaining.Milliseconds <= 60_000 || *remaining.Milliseconds > 120_000 {
			t.Fatalf("the renewed lock's remaining TTL is %+v, %v, %v", remaining, found, err)
		}
		expectEqual(t, transactIf(t, one, client.AtValue{Key: lock, Value: mine}, client.Put{Key: []byte("written"), Value: []byte("v")}), true)
		expectEqual(t, release(mine), true)
		expectEqual(t, release(mine), false)
		expectEqual(t, acquire(yours, 1), true)
		// An expired lock passes to the next holder without a release.
		for deadline := time.Now().Add(10 * time.Second); !acquire(mine, 60_000); {
			if time.Now().After(deadline) {
				t.Fatal("the lock with a TTL of a millisecond is still held")
			}
		}
		expectEqual(t, renew(yours, 60_000), false)
		expectEqual(t, transactIf(t, one, client.AtValue{Key: lock, Value: yours}, client.Put{Key: []byte("written"), Value: []byte("late")}), false)
	})
}

func TestClientsPutWithTTL(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, k := fixture.one, []byte("k")
		_, found, err := one.RemainingTTL(k)
		expectEqual(t, found || err != nil, false)
		version := must(one.PutWithTTL(k, []byte("v"), maxTTLMilliseconds))(t)
		remaining, found, err := one.RemainingTTL(k)
		if err != nil || !found || remaining.Version != version || remaining.Milliseconds == nil || *remaining.Milliseconds > maxTTLMilliseconds || *remaining.Milliseconds < maxTTLMilliseconds-60_000 {
			t.Fatalf("the remaining TTL is %+v, %v, %v", remaining, found, err)
		}
		version = must(one.Put(k, []byte("v")))(t)
		remaining, found, err = one.RemainingTTL(k)
		if err != nil || !found || remaining != (client.RemainingTTL{Version: version}) {
			t.Fatalf("a put without a TTL leaves %+v, %v, %v", remaining, found, err)
		}
		_, err = one.PutWithTTL(k, nil, 0)
		expectStatus(t, err, statusMalformed)
	})
}

func TestClientsLease(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, key, me, you := fixture.one, []byte("lease"), []byte("me"), []byte("you")
		before := time.Now().UnixNano()
		taken := must(one.Lease(key, me, 60_000))(t)
		if !taken.Taken || taken.Expiry < uint64(before+int64(time.Minute)) || taken.Expiry > uint64(time.Now().Add(time.Minute).UnixNano()) {
			t.Fatalf("the lease is %v", taken)
		}
		expectEqual(t, must(one.Lease(key, you, 1))(t), client.Lease{Expiry: taken.Expiry})
		expectEqual(t, must(one.Lease(key, me, 1))(t).Taken, true)
		time.Sleep(10 * time.Millisecond)
		expectEqual(t, must(one.Lease(key, you, 1))(t).Taken, true)
	})
}

func TestClientsProjectsAndCredentials(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		one, k := fixture.one, []byte("k")
		versionOfOne := must(one.Put(k, []byte("of one")))(t)
		two := fixture.loginAs("two", "the password of two")
		_, found, err := two.Get(k)
		expectEqual(t, []any{found, err}, []any{false, nil})
		expectEntries(t, drain(t, two, prefixScan("", client.ScanOptions{})), nil)
		_, err = two.ListCredentials()
		expectStatus(t, err, statusForbidden)
		for _, wrong := range [][2]string{{"one", "the password of two"}, {"three", "the password of one"}, {"admin", ""}} {
			_, err := fixture.dial(t, fixture.address, fixture.certificate, wrong[0], wrong[1])
			expectStatus(t, err, statusAuthenticationFailed)
		}
		admin := fixture.loginAs("admin", adminPassword)
		expectEqual(t, must(admin.ListCredentials())(t), []string{"one", "two"})
		if err := admin.SetCredential("three", "first"); err != nil {
			t.Fatal(err)
		}
		replaced := fixture.loginAs("three", "first")
		versionOfThree := must(replaced.Put(k, []byte("of three")))(t)
		if err := admin.SetCredential("three", "second"); err != nil {
			t.Fatal(err)
		}
		var answered *client.ServerError
		if _, _, err := replaced.Get(k); err == nil || errors.As(err, &answered) {
			t.Fatalf("the connection of the replaced credential answered %v", err)
		}
		entry, _, err := fixture.loginAs("three", "second").Get(k)
		expectEqual(t, []any{entry, err}, []any{client.Entry{Key: k, Value: []byte("of three"), Version: versionOfThree, HasValue: true}, nil})
		_, err = admin.DeleteProjectKeys("three")
		expectStatus(t, err, statusInvalid)
		expectEqual(t, must(admin.DeleteCredential("three"))(t), true)
		expectEqual(t, must(admin.DeleteCredential("three"))(t), false)
		expectEqual(t, must(admin.DeleteProjectKeys("three"))(t), uint64(1))
		expectEqual(t, must(admin.ListCredentials())(t), []string{"one", "two"})
		entry, _, err = one.Get(k)
		expectEqual(t, []any{entry, err}, []any{client.Entry{Key: k, Value: []byte("of one"), Version: versionOfOne, HasValue: true}, nil})
	})
}

func TestClientsCompressionDictionary(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		sample := bytes.Repeat([]byte(`{"id":1,"status":"active","labels":["alpha","beta"]},`), 20)
		admin := fixture.loginAs("admin", adminPassword)
		if err := admin.SetCompressionDictionary(1, sample); err != nil {
			t.Fatal(err)
		}
		for _, refused := range []struct {
			number     uint32
			dictionary []byte
		}{{1, sample}, {0, sample}, {2, nil}, {2, make([]byte, 32*1024+1)}} {
			expectStatus(t, admin.SetCompressionDictionary(refused.number, refused.dictionary), statusInvalid)
		}
		expectStatus(t, fixture.one.SetCompressionDictionary(2, sample), statusForbidden)
		value := bytes.Repeat(bytes.ReplaceAll(sample, []byte("alpha"), []byte("gamma")), 3)
		version := must(fixture.one.Put([]byte("shaped"), value))(t)
		entry, _, err := fixture.one.Get([]byte("shaped"))
		expectEqual(t, []any{entry, err}, []any{client.Entry{Key: []byte("shaped"), Value: value, Version: version, HasValue: true}, nil})
	})
}

func TestClientsCertificateChecks(t *testing.T) {
	forEachClientFixture(t, func(t *testing.T, fixture clientFixture) {
		other := t.TempDir()
		newCertificate(t, other)
		_, port, _ := strings.Cut(fixture.address, ":")
		for _, wrong := range [][2]string{{fixture.address, filepath.Join(other, "certificate.pem")}, {"localhost:" + port, fixture.certificate}} {
			_, err := fixture.dial(t, wrong[0], wrong[1], "one", "the password of one")
			var unverified *tls.CertificateVerificationError
			if !errors.As(err, &unverified) {
				t.Fatalf("the login at %s got the error %v", wrong[0], err)
			}
		}
	})
}

// A deadlineRecorder counts the deadlines that a client sets, and notes the time that each write has left.
type deadlineRecorder struct {
	net.Conn
	deadline time.Time
	set      int
	left     []time.Duration
}

func (recorder *deadlineRecorder) SetDeadline(deadline time.Time) error {
	recorder.deadline, recorder.set = deadline, recorder.set+1
	return recorder.Conn.SetDeadline(deadline)
}

func (recorder *deadlineRecorder) Write(content []byte) (int, error) {
	recorder.left = append(recorder.left, time.Until(recorder.deadline))
	return recorder.Conn.Write(content)
}

func TestClientDeadlinesFollowTimeout(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	var recorder *deadlineRecorder
	connection, err := client.Dialer{Wrap: func(connection net.Conn) net.Conn {
		recorder = &deadlineRecorder{Conn: connection}
		return recorder
	}}.Dial(address, "admin", adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	// A shorter Timeout and then a longer one each move the deadline.
	for _, timeout := range []time.Duration{time.Minute, 10 * time.Second, time.Hour} {
		connection.Timeout, recorder.set, recorder.left = timeout, 0, nil
		for range 100 {
			if _, err := connection.ListCredentials(); err != nil {
				t.Fatal(err)
			}
		}
		if recorder.set > 1 {
			t.Fatalf("100 requests under the Timeout %v set %d deadlines", timeout, recorder.set)
		}
		for _, left := range recorder.left {
			if left < timeout-time.Second || left > timeout+timeout/4 {
				t.Fatalf("a write had %v left under the Timeout %v", left, timeout)
			}
		}
	}
}

// dialScripted dials a server that answers the login with OK and the nth request after it with the frames of
// replies[n], and then reads on. It sends to the returned channel after it has read each request, the login included.
func dialScripted(t *testing.T, dial dialer, replies ...[][]byte) (clientUnderTest, <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	received := make(chan struct{}, 1+len(replies))
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		reader := bufio.NewReader(connection)
		for _, frames := range append([][][]byte{{{statusOK}}}, replies...) {
			if _, _, err := readFrame(reader, maxHelloBytes, nil); err != nil {
				return
			}
			received <- struct{}{}
			for _, frame := range frames {
				connection.Write(appendBytes(nil, frame))
			}
		}
		io.Copy(io.Discard, reader)
	}()
	return mustDial(t, dial, listener.Addr().String(), "", "one", "password"), received
}

// numberReply returns an OK reply of one number, and getReply the OK reply to a Get of a key that the project has.
func numberReply(number uint64) []byte {
	return binary.BigEndian.AppendUint64([]byte{statusOK}, number)
}

func getReply(value string) []byte {
	return appendBytes(append(binary.BigEndian.AppendUint64([]byte{statusOK, 1}, 7), 1), []byte(value))
}

// TestClientsReadEveryReplyBeforeAFailure fails one request of a call that sends several. The call must return that
// failure, and the next call must read its own reply.
func TestClientsReadEveryReplyBeforeAFailure(t *testing.T) {
	failed := append([]byte{statusInvalid}, "scripted"...)
	forEachClient(t, func(t *testing.T, dial dialer) {
		requireGet := func(connected clientUnderTest) {
			t.Helper()
			entry, found, err := connected.Get([]byte("key"))
			if err != nil || !found || string(entry.Value) != "value" {
				t.Errorf("the get after the failure returned the value %q, found %v, error %v", entry.Value, found, err)
			}
		}
		connected, _ := dialScripted(t, dial, [][]byte{failed}, [][]byte{numberReply(5)}, [][]byte{getReply("value")})
		_, err := connected.PutMany([]client.Pair{{Key: []byte("a")}, {Key: []byte("b")}})
		expectStatus(t, err, statusInvalid)
		requireGet(connected)

		connected, _ = dialScripted(t, dial, [][]byte{failed}, [][]byte{numberReply(5)}, [][]byte{getReply("value")})
		_, err = connected.readSet(t).Count(nil)
		expectStatus(t, err, statusInvalid)
		requireGet(connected)
	})
}

// TestClientRefusesCallsAfterATimeout leaves a get without a reply until the next request, so the late reply would be
// the next get's.
func TestClientRefusesCallsAfterATimeout(t *testing.T) {
	dialed, _ := dialScripted(t, dialGoClient, nil, [][]byte{getReply("late"), getReply("value")})
	connected := dialed.(goClient)
	connected.Timeout = 20 * time.Millisecond
	if _, _, err := connected.Get([]byte("a")); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a get without a reply returned the error %v", err)
	}
	connected.Timeout = time.Minute
	if entry, _, err := connected.Get([]byte("b")); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the next get returned the value %q and the error %v", entry.Value, err)
	}
}

// TestClientsPythonRefusesCallsAfterAnInterrupt interrupts a get that waits for its reply, as Ctrl-C does, and leaves
// the reply until the next request.
func TestClientsPythonRefusesCallsAfterAnInterrupt(t *testing.T) {
	requirePython(t)
	connected, received := dialScripted(t, dialPythonClient, nil, [][]byte{getReply("late"), getReply("value")})
	python := connected.(pythonClient).runner
	<-received
	python.send(runnerRequest{Op: "get", Key: []byte("a")})
	<-received
	if err := python.process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	if reply := python.receive(); reply.Error != "interrupt" {
		t.Fatalf("the interrupted get returned %+v", reply)
	}
	if reply, _ := python.call(runnerRequest{Op: "get", Key: []byte("b")}); reply.Error != "connection" {
		t.Errorf("the next get returned %+v", reply)
	}
}
