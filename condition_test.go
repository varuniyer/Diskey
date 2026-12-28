package main

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/varuniyer/diskey/caps"
	"github.com/varuniyer/diskey/store"
)

// unchanged is a transaction that puts the key 0 when every key from start to end is as it was at since.
func unchanged(start, end string, since uint64) []byte {
	return transactionRequest([]condition{{key: []byte(start), end: []byte(end), since: since, onRange: true}},
		[]effect{{operation: effectPut, key: []byte("0"), value: []byte("1")}})
}

func TestARangeConditionOverTheWire(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	client, writer := newProject(t, address, nil, "one"), login(t, address, nil, "one", "one password")
	for _, key := range []string{"a/1", "a/2", "b/1"} {
		client.must(t, statusOK, putRequest(key, "x"))
	}
	_, since := client.rangeScan(t, "a/", "b", flagKeysOnly, "", everything)
	client.must(t, statusOK, unchanged("a/", "b", since))
	client.must(t, statusOK, unchanged("a/", "", since))
	// A write outside the range leaves the condition.
	writer.must(t, statusOK, putRequest("b/2", "x"))
	writer.must(t, statusOK, putRequest("a", "x"))
	client.must(t, statusOK, unchanged("a/", "b", since))
	client.must(t, statusRefused, unchanged("a/", "", since))
	for name, change := range map[string][]byte{
		"an insert":      putRequest("a/3", "x"),
		"a put":          putRequest("a/1", "y"),
		"a delete":       deleteRequest("a/2"),
		"a range delete": rangeDeleteRequest("a/", "b", 10),
	} {
		_, since = client.rangeScan(t, "a/", "b", flagKeysOnly, "", everything)
		client.must(t, statusOK, unchanged("a/", "b", since))
		writer.must(t, statusOK, putRequest("a/0", name))
		client.must(t, statusRefused, unchanged("a/", "b", since))
		_, since = client.rangeScan(t, "a/", "b", flagKeysOnly, "", everything)
		writer.must(t, statusOK, change)
		if name == "a delete" || name == "a range delete" {
			client.must(t, statusRefused, unchanged("a/", "b", since))
		}
		if _, held := client.rangeScan(t, "a/", "b", flagKeysOnly, "", everything); held <= since {
			t.Fatalf("%s left the sequence at %d", name, held)
		}
	}
	// A key that another request of the same pipelined requests puts refuses the condition behind it.
	_, since = client.rangeScan(t, "a/", "b", flagKeysOnly, "", everything)
	if err := client.send(putRequest("a/9", "x")); err != nil {
		t.Fatal(err)
	}
	if err := client.send(unchanged("a/", "b", since)); err != nil {
		t.Fatal(err)
	}
	for _, status := range []byte{statusOK, statusRefused} {
		if reply, err := client.receive(); err != nil || reply[0] != status {
			t.Fatalf("a put and a condition behind it in one set of pipelined requests answered %v with %v, and %d is expected", reply, err, status)
		}
	}
}

func TestADeletedKeyRefusesAConditionAtTheSequenceBefore(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("k", "x"))
	_, before := client.rangeScan(t, "", "", flagKeysOnly, "", 0)
	deleted := client.must(t, statusOK, deleteRequest("k")).uint64()
	client.must(t, statusRefused, unchanged("", "", before))
	client.must(t, statusOK, unchanged("", "", deleted))
}

func TestRangeConditionLimits(t *testing.T) {
	runningServer, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	sequence := client.must(t, statusOK, putRequest("k", "x")).uint64()
	ranges := func(count int, since uint64) []byte {
		conditions := make([]condition, count)
		for i := range conditions {
			conditions[i] = condition{key: []byte("a"), end: []byte("b"), since: since, onRange: true}
		}
		return transactionRequest(conditions, nil)
	}
	client.must(t, statusOK, ranges(caps.RangeConditions, sequence))
	client.must(t, statusInvalid, ranges(caps.RangeConditions+1, sequence))
	client.must(t, statusInvalid, ranges(1, sequence+1))
	keys := func(count int) []byte {
		conditions := make([]condition, count)
		for i := range conditions {
			conditions[i] = condition{key: fmt.Appendf(nil, "missing%d", i), absent: true}
		}
		return transactionRequest(conditions, nil)
	}
	client.must(t, statusOK, keys(caps.KeyConditions))
	client.must(t, statusInvalid, keys(caps.KeyConditions+1))
	// A range that holds one key more than the 1,000,000 that docs/limits.md gives as the scan limit.
	if err := runningServer.store.Update(func(transaction *store.Transaction) error {
		for i := range 1_000_001 {
			transaction.Put(fmt.Appendf(nil, "pone\x00big%07d", i), nil)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, sequence = client.rangeScan(t, "", "", flagKeysOnly, "", 0)
	client.must(t, statusInvalid, unchanged("big", "bih", sequence))
	client.must(t, statusOK, unchanged("big0000000", "big0000010", sequence))
}

// TestARangeConditionStaysInsideItsPrefix lets projects whose names share a prefix put and delete keys that hold
// 0xff bytes, and requires that each project's writes leave every other project's range condition as it was.
func TestARangeConditionStaysInsideItsPrefix(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	keys := []string{"", "\x00", "k", "\xff", "\xff\xff"}
	names := []string{"a", "ab", "b"}
	projects := map[string]*testClient{}
	for _, name := range names {
		projects[name] = newProject(t, address, nil, name)
		projects[name].must(t, statusOK, putRequest("k", name))
	}
	for _, name := range names {
		_, since := projects[name].rangeScan(t, "", "", flagKeysOnly, "", 0)
		for _, other := range names {
			if other == name {
				continue
			}
			for _, key := range keys {
				projects[other].must(t, statusOK, putRequest(key, other))
				projects[other].must(t, statusOK, deleteRequest(key))
			}
			projects[other].must(t, statusOK, rangeDeleteRequest("", "", 100))
		}
		projects[name].must(t, statusOK, unchanged("", "", since))
		projects[name].must(t, statusOK, unchanged("\xff", "", since))
		projects[name].must(t, statusOK, putRequest("\xff\xff", name))
		projects[name].must(t, statusRefused, unchanged("\xff", "", since))
	}
}

// valueIs returns a condition that holds while the key holds the value.
func valueIs(key, value string) condition {
	return condition{key: []byte(key), onValue: true, value: []byte(value)}
}

func putEffect(key, value string) []effect {
	return []effect{{operation: effectPut, key: []byte(key), value: []byte(value)}}
}

func deleteEffect(key string) []effect { return []effect{{operation: effectDelete, key: []byte(key)}} }

func TestValueConditionsOverTheWire(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("k", "abc"))
	client.must(t, statusOK, putRequest("empty", ""))
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("k", "abd")}, putEffect("k", "next")))
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("k", "ab")}, putEffect("k", "next")))
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("absent", "")}, putEffect("k", "next")))
	client.must(t, statusOK, transactionRequest([]condition{valueIs("empty", "")}, nil))
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("empty", "x")}, nil))
	client.must(t, statusOK, transactionRequest([]condition{valueIs("k", "abc")}, putEffect("k", "next")))
	if value, _, _ := client.get(t, "k"); value != "next" {
		t.Fatalf("k holds %q", value)
	}
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("k", "abc")}, deleteEffect("k")))
	client.must(t, statusOK, transactionRequest([]condition{valueIs("k", "next")}, deleteEffect("k")))
	if _, _, found := client.get(t, "k"); found {
		t.Fatal("a delete under a value condition left the key")
	}
	// A refused value condition leaves every effect out, and two conditions both have to hold.
	client.must(t, statusOK, putRequest("a", "1"))
	client.must(t, statusOK, putRequest("b", "2"))
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("a", "1"), valueIs("b", "3")}, putEffect("a", "changed")))
	if value, _, _ := client.get(t, "a"); value != "1" {
		t.Fatalf("a refused transaction left a as %q", value)
	}
	client.must(t, statusOK, transactionRequest([]condition{valueIs("a", "1"), valueIs("b", "2")}, putEffect("a", "changed")))
}

func TestAValueConditionSeesTheWritesOfItsOwnCommit(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	for _, body := range [][]byte{
		putRequest("seq", "1"),
		transactionRequest([]condition{valueIs("seq", "1")}, putEffect("seq", "2")),
		transactionRequest([]condition{valueIs("seq", "1")}, putEffect("seq", "3")),
		transactionRequest([]condition{valueIs("seq", "2")}, deleteEffect("seq")),
		transactionRequest([]condition{valueIs("seq", "")}, nil),
	} {
		client.send(body)
	}
	for i, status := range []byte{statusOK, statusOK, statusRefused, statusOK, statusRefused} {
		if reply, err := client.receive(); err != nil || reply[0] != status {
			t.Fatalf("pipelined write %d answers %v, %v", i, reply, err)
		}
	}
}

func TestALeaseReleasesItselfByValue(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	held := string(binary.BigEndian.AppendUint64(nil, client.must(t, statusOK, leaseRequest("lock", "me", 60_000)).uint64()))
	client.must(t, statusRefused, transactionRequest([]condition{valueIs("lock", held+"you")}, deleteEffect("lock")))
	client.must(t, statusOK, transactionRequest([]condition{valueIs("lock", held+"me")}, deleteEffect("lock")))
}

func TestValueConditionsStayInsideTheProject(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	project, prefixProject := newProject(t, address, nil, "a"), newProject(t, address, nil, "ab")
	project.must(t, statusOK, putRequest("k", "A"))
	prefixProject.must(t, statusOK, putRequest("k", "AB"))
	project.must(t, statusRefused, transactionRequest([]condition{valueIs("k", "AB")}, nil))
	project.must(t, statusOK, transactionRequest([]condition{valueIs("k", "A")}, nil))
	prefixProject.must(t, statusOK, transactionRequest([]condition{valueIs("k", "AB")}, deleteEffect("k")))
	if value, _, _ := project.get(t, "k"); value != "A" {
		t.Fatalf("a holds %q", value)
	}
	login(t, address, nil, adminName, adminPassword).must(t, statusForbidden, transactionRequest([]condition{valueIs("k", "A")}, nil))
}

// TestValueConditionsMatchAMap compares a sequential client with a map over random writes that name the key's value.
func TestValueConditionsMatchAMap(t *testing.T) {
	_, address := startServer(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	random := rand.New(rand.NewPCG(1, 2))
	model := map[string]string{}
	for step := range 1500 {
		key := fmt.Sprintf("k%d", random.IntN(6))
		held, found := model[key]
		want := held
		if random.IntN(2) == 0 {
			want = strings.Repeat(string(rune('a'+random.IntN(3))), random.IntN(4))
		}
		holds := found && want == held
		effects := putEffect(key, "z")
		if random.IntN(2) == 0 {
			effects = deleteEffect(key)
		}
		status := byte(statusRefused)
		if holds {
			status = statusOK
		}
		client.must(t, status, transactionRequest([]condition{valueIs(key, want)}, effects))
		if holds && effects[0].operation == effectDelete {
			delete(model, key)
		} else if holds {
			model[key] = "z"
		}
		if random.IntN(3) == 0 {
			value := strings.Repeat(string(rune('a'+random.IntN(3))), random.IntN(4))
			client.must(t, statusOK, putRequest(key, value))
			model[key] = value
		}
		got, _, present := client.get(t, key)
		if modeled, ok := model[key]; present != ok || got != modeled {
			t.Fatalf("step %d: %s holds %q (%v), the model holds %q (%v)", step, key, got, present, modeled, ok)
		}
	}
}

// TestAPromotedReplicaRefusesAVersionThatNamesAnotherValue promotes a replica that is behind its primary. The
// replica then gives the sequence number of a commit that it lacks to another write, so a version condition holds
// for a different value than the client read, and a value condition refuses it.
func TestAPromotedReplicaRefusesAVersionThatNamesAnotherValue(t *testing.T) {
	_, address := startPrimary(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("k", "first"))
	running := startReplica(t, t.TempDir(), address, "")
	running.waitFor(t, 1)
	running.stop()
	running.store.Close()
	client.must(t, statusOK, putRequest("k", "read"))
	_, readVersion, _ := client.get(t, "k")
	opened, err := store.Open(running.directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { opened.Close() })
	_, promoted := serveStore(t, opened, nil, keepLimits)
	promotedClient := login(t, promoted, nil, "one", "one password")
	promotedClient.must(t, statusOK, putRequest("k", "other"))
	if _, held, _ := promotedClient.get(t, "k"); held != readVersion {
		t.Fatalf("the promoted server holds k at version %d, and the test needs %d", held, readVersion)
	}
	promotedClient.must(t, statusRefused, transactionRequest([]condition{valueIs("k", "read")}, putEffect("k", "mine")))
	promotedClient.must(t, statusOK, transactionRequest([]condition{{key: []byte("k"), version: readVersion}}, putEffect("k", "mine")))
}
