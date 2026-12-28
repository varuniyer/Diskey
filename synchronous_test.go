package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/varuniyer/diskey/client"
	"github.com/varuniyer/diskey/store"
)

// These are the liveness window and timeout of the primaries under synchronousLimits, and their stream wait is
// 50 ms, so a replica that keeps asking stays inside the window.
const (
	testLiveness = 800 * time.Millisecond
	testTimeout  = 600 * time.Millisecond
)

func synchronousLimits(serverLimits *limits) {
	serverLimits.replicaLiveness, serverLimits.synchronousTimeout, serverLimits.streamWait = testLiveness, testTimeout, 50*time.Millisecond
}

// startWaitingPrimary serves a primary with a project named one and a key, and then makes its writes wait for
// required replicas. The project's credential is written before the wait begins.
func startWaitingPrimary(t *testing.T, required int) (*server, string, *testClient) {
	t.Helper()
	runningServer, address := startPrimary(t, nil, synchronousLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("seed", "1"))
	runningServer.waitForReplicas(required)
	return runningServer, address, client
}

// A scriptedReplica is a connection that logs in with the replication credential and reports the sequence numbers that
// the test chooses, which stand for a replica's synced log.
type scriptedReplica struct {
	primary  *store.Store
	client   *testClient
	identity []byte
}

func newScriptedReplica(t *testing.T, runningServer *server, address string, number byte) *scriptedReplica {
	t.Helper()
	identity := make([]byte, identityBytes)
	identity[0] = number
	return &scriptedReplica{primary: runningServer.store, client: login(t, address, nil, replicationName, replicationPassword), identity: identity}
}

// report sends operation 21 at the end of the primary's log and returns the reply's three fields.
func (scripted *scriptedReplica) report(t *testing.T, sequence uint64) (state byte, required, counted uint32) {
	t.Helper()
	position, err := scripted.primary.LogPosition()
	if err != nil {
		t.Fatal(err)
	}
	reply := scripted.client.must(t, statusOK, synchronousStreamRequest(position.Segment, uint64(position.Size), position.Tail, scripted.identity, sequence))
	reply.byte()
	reply.uint32()
	reply.uint64()
	reply.uint64()
	reply.bytes()
	state, required, counted = reply.byte(), reply.uint32(), reply.uint32()
	if !reply.whole || len(reply.rest) != 0 {
		t.Fatal("the reply to operation 21 has another shape than the protocol's")
	}
	return state, required, counted
}

// callAsync sends a request on a connection of its own and returns the channel that receives the reply.
func callAsync(t *testing.T, address string, body []byte) <-chan []byte {
	t.Helper()
	client := login(t, address, nil, "one", "one password")
	replies := make(chan []byte, 1)
	go func() {
		reply, err := client.call(body)
		if err != nil {
			reply = []byte{255}
		}
		replies <- reply
	}()
	return replies
}

func committedSequence(runningServer *server) uint64 {
	sequence, _ := runningServer.committed()
	return sequence
}

func receiveWithin(t *testing.T, replies <-chan []byte, wait time.Duration) ([]byte, bool) {
	t.Helper()
	select {
	case reply := <-replies:
		return reply, true
	case <-time.After(wait):
		return nil, false
	}
}

func TestAReplicaWhosePositionDivergedDoesNotCountForAWrite(t *testing.T) {
	for name, position := range map[string]struct {
		offset uint64
		tail   []byte
	}{
		"a tail of another history":             {12, []byte("twelve bytes")},
		"a sequence number above the primary's": {0, nil},
	} {
		t.Run(name, func(t *testing.T) {
			runningServer, address, client := startWaitingPrimary(t, 1)
			diverged := newScriptedReplica(t, runningServer, address, 1)
			diverged.client.must(t, statusOK, synchronousStreamRequest(0, position.offset, position.tail, diverged.identity, 1<<40))
			client.must(t, statusTooFewReplicas, putRequest("k", "v"))
		})
	}
}

func TestAReportFromASegmentsStartCountsOnlyWithTheSegmentsFirstSequence(t *testing.T) {
	runningServer, address := startPrimary(t, nil, synchronousLimits)
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("seed", "1"))
	if err := runningServer.store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	client.must(t, statusOK, putRequest("after", "2"))
	runningServer.waitForReplicas(1)
	position, err := runningServer.store.LogPosition()
	if err != nil {
		t.Fatal(err)
	}
	diverged := newScriptedReplica(t, runningServer, address, 1)
	diverged.client.must(t, statusOK, synchronousStreamRequest(position.Segment, 0, nil, diverged.identity, position.Sequence))
	client.must(t, statusTooFewReplicas, putRequest("k", "v"))
}

func TestWritesGetTooFewReplicasWhileNoReplicaIsUpToDate(t *testing.T) {
	runningServer, address, client := startWaitingPrimary(t, 1)
	before := committedSequence(runningServer)
	client.must(t, statusTooFewReplicas, putRequest("k", "v"))
	login(t, address, nil, adminName, adminPassword).must(t, statusTooFewReplicas, setCredentialRequest("two", "other"))
	if committedSequence(runningServer) != before {
		t.Fatalf("refused writes moved the store from sequence %d to %d", before, committedSequence(runningServer))
	}
	if _, _, found := client.get(t, "k"); found {
		t.Fatal("a refused put left its key")
	}
	// A replica that sends operation 20 is ignored.
	plain := login(t, address, nil, replicationName, replicationPassword)
	plain.must(t, statusOK, streamRequest(0, 0, nil))
	client.must(t, statusTooFewReplicas, putRequest("k", "v"))
	// A replica below the primary's sequence is behind, and the primary refuses until it reaches that sequence.
	scripted := newScriptedReplica(t, runningServer, address, 1)
	if state, required, counted := scripted.report(t, 0); state != 1 || required != 1 || counted != 0 {
		t.Fatalf("a replica at 0 of %d reports state %d, %d required, %d counted", before, state, required, counted)
	}
	client.must(t, statusTooFewReplicas, putRequest("k", "v"))
	if state, required, counted := scripted.report(t, before); state != 2 || required != 1 || counted != 1 {
		t.Fatalf("a replica at %d reports state %d, %d required, %d counted", before, state, required, counted)
	}
}

func TestAWriteAnswersOKOnlyAfterTheReplicaReportsItsSequence(t *testing.T) {
	runningServer, address, _ := startWaitingPrimary(t, 1)
	scripted := newScriptedReplica(t, runningServer, address, 1)
	scripted.report(t, committedSequence(runningServer))
	replies := callAsync(t, address, putRequest("k", "v"))
	if reply, answered := receiveWithin(t, replies, testTimeout/3); answered {
		t.Fatalf("the put answered %v before the replica reported its sequence", reply)
	}
	committed := committedSequence(runningServer)
	// A report below the write's sequence leaves the write waiting.
	scripted.report(t, committed-1)
	if reply, answered := receiveWithin(t, replies, testTimeout/6); answered {
		t.Fatalf("the put answered %v when the replica reported the sequence before it", reply)
	}
	scripted.report(t, committed)
	reply, answered := receiveWithin(t, replies, 5*time.Second)
	if !answered || reply[0] != statusOK || binary.BigEndian.Uint64(reply[1:]) != committed {
		t.Fatalf("the put answered %v, %v after the replica reported sequence %d", reply, answered, committed)
	}
}

func TestAWriteTheReplicaLeavesUnconfirmedAnswersUnconfirmedAndStaysCommitted(t *testing.T) {
	runningServer, address, client := startWaitingPrimary(t, 1)
	scripted := newScriptedReplica(t, runningServer, address, 1)
	scripted.report(t, committedSequence(runningServer))
	started := time.Now()
	reply := client.must(t, statusUnconfirmed, putRequest("k", "v"))
	if waited := time.Since(started); waited < testTimeout {
		t.Fatalf("the put answered Unconfirmed after %v, and the timeout is %v", waited, testTimeout)
	}
	if got := reply.uint64(); got != committedSequence(runningServer) || !reply.whole || len(reply.rest) != 0 {
		t.Fatalf("the reply names sequence %d, and the store is at %d", got, committedSequence(runningServer))
	}
	if value, _, found := client.get(t, "k"); !found || value != "v" {
		t.Fatalf("the primary reads k as %q, %v after the status Unconfirmed", value, found)
	}
	// The replica stays counted while it is alive, so the next write waits again and the connection stays open.
	scripted.report(t, committedSequence(runningServer)-1)
	client.must(t, statusUnconfirmed, putRequest("k", "w"))
	// A replica silent for longer than the liveness window leaves the count.
	time.Sleep(testLiveness + 100*time.Millisecond)
	client.must(t, statusTooFewReplicas, putRequest("k", "x"))
}

func TestARefusedTransactionDoesNotWaitForReplicas(t *testing.T) {
	runningServer, address, client := startWaitingPrimary(t, 1)
	scripted := newScriptedReplica(t, runningServer, address, 1)
	scripted.report(t, committedSequence(runningServer))
	started := time.Now()
	client.must(t, statusRefused, transactionRequest([]condition{{key: []byte("seed"), version: 999}}, []effect{{operation: effectPut, key: []byte("k"), value: []byte("v")}}))
	if waited := time.Since(started); waited > testTimeout/2 {
		t.Fatalf("a refused transaction waited %v for replicas", waited)
	}
}

func TestWritesWaitForEachRequiredReplicaAndCountOneIdentityOnce(t *testing.T) {
	runningServer, address, client := startWaitingPrimary(t, 2)
	first, second := newScriptedReplica(t, runningServer, address, 1), newScriptedReplica(t, runningServer, address, 2)
	first.report(t, committedSequence(runningServer))
	// The same identity on a second connection is one replica.
	sameIdentity := &scriptedReplica{primary: runningServer.store, client: login(t, address, nil, replicationName, replicationPassword), identity: first.identity}
	sameIdentity.report(t, committedSequence(runningServer))
	client.must(t, statusTooFewReplicas, putRequest("k", "v"))
	second.report(t, committedSequence(runningServer))
	before := committedSequence(runningServer)
	replies := callAsync(t, address, putRequest("k", "v"))
	for committedSequence(runningServer) == before {
		time.Sleep(5 * time.Millisecond)
	}
	committed := committedSequence(runningServer)
	first.report(t, committed)
	if reply, answered := receiveWithin(t, replies, testTimeout/6); answered {
		t.Fatalf("one of two replicas reported the write and the put answered %v", reply)
	}
	second.report(t, committed)
	if reply, answered := receiveWithin(t, replies, 5*time.Second); !answered || reply[0] != statusOK {
		t.Fatalf("both replicas reported the write and the put answered %v, %v", reply, answered)
	}
}

func TestAnEndedConnectionRemovesItsReplicaAtOnce(t *testing.T) {
	runningServer, address, client := startWaitingPrimary(t, 1)
	scripted := newScriptedReplica(t, runningServer, address, 1)
	scripted.report(t, committedSequence(runningServer))
	scripted.client.socket.Close()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if reply, err := client.call(putRequest("k", "v")); err == nil && reply[0] == statusTooFewReplicas {
			return
		}
	}
	t.Fatal("a replica whose connection ended stayed in the count")
}

func TestARealSynchronousReplicaHoldsEveryWriteThatWasAcknowledged(t *testing.T) {
	runningServer, address := startPrimary(t, nil, func(serverLimits *limits) { serverLimits.synchronousTimeout = 10 * time.Second })
	client := newProject(t, address, nil, "one")
	runningServer.waitForReplicas(1)
	running := startReplicaOf(t, t.TempDir(), address, "", true)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if reply, _ := client.call(putRequest("ready", "1")); len(reply) > 0 && reply[0] == statusOK {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the primary answered %v for ten seconds", reply)
		}
	}
	var wait sync.WaitGroup
	for clientNumber := range 8 {
		writer := login(t, address, nil, "one", "one password")
		wait.Add(1)
		go func() {
			defer wait.Done()
			for n := range 30 {
				reply, err := writer.call(putRequest(fmt.Sprint("k", clientNumber), fmt.Sprint(n)))
				if err != nil || reply[0] != statusOK {
					t.Errorf("a put answered %v, %v", reply, err)
					return
				}
				// The reply shows that the replica synced the commit before the primary answered.
				if position, _ := running.store.LogPosition(); position.Sequence < binary.BigEndian.Uint64(reply[1:]) {
					t.Errorf("the put at sequence %d answered while the replica is at %d", binary.BigEndian.Uint64(reply[1:]), position.Sequence)
					return
				}
			}
		}()
	}
	wait.Wait()
	state, found, err := readSynchronousState(running.directory)
	if err != nil || !found || state.state != 2 || state.required != 1 || state.counted != 1 {
		t.Fatalf("the replica's state file holds %v, %v, %v", state, found, err)
	}
}

func TestAPrimaryWithoutSynchronousReplicasAnswersZerosToOperation21(t *testing.T) {
	runningServer, address := startPrimary(t, nil, keepLimits)
	scripted := newScriptedReplica(t, runningServer, address, 1)
	if state, required, counted := scripted.report(t, 7); state != 0 || required != 0 || counted != 0 {
		t.Fatalf("the fields are %d, %d, %d", state, required, counted)
	}
}

func waitForRequests(t *testing.T, primary *scriptedPrimary, count int) []request {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if got := primary.received(); len(got) >= count {
			return got
		}
	}
	t.Fatalf("the scripted primary received %d requests, and the test waits for %d", len(primary.received()), count)
	return nil
}

func TestASynchronousReplicaSendsItsIdentityAndRecordsTheReportedState(t *testing.T) {
	reported := []byte{store.UpToDate, 0, 0, 0, 1, 0, 0, 0, 1}
	var mutex sync.Mutex
	primary := startScriptedPrimary(t, func(request) []byte {
		mutex.Lock()
		defer mutex.Unlock()
		return streamAnswer(0, reported...)
	})
	directory := t.TempDir()
	replicaUnderTest := startReplicaOf(t, directory, primary.address, "", true).replica
	got := waitForRequests(t, primary, 2)
	if got[0].operation != operationStreamSynchronous || !bytes.Equal(got[0].identity, replicaUnderTest.identity) || got[0].storedSequence != 0 {
		t.Fatalf("the first request is operation %d with identity %x and sequence %d", got[0].operation, got[0].identity, got[0].storedSequence)
	}
	state, found, err := readSynchronousState(directory)
	if err != nil || !found || state != (synchronousState{state: store.UpToDate, required: 1, counted: 1}) {
		t.Fatalf("the state file holds %v, %v, %v", state, found, err)
	}
	// A change of the reported state replaces the file.
	mutex.Lock()
	reported = []byte{store.Behind, 0, 0, 0, 1, 0, 0, 0, 0}
	mutex.Unlock()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if state, _, _ := readSynchronousState(directory); state.state == store.Behind {
			if state.counted != 0 || state.required != 1 {
				t.Fatalf("the state file holds %v after the change", state)
			}
			return
		}
	}
	t.Fatal("the state file kept the first state after the primary reported another")
}

func TestAReplicaOutsideTheModeSendsOperation20AndWritesTheFilesNowhere(t *testing.T) {
	primary := startScriptedPrimary(t, func(request) []byte { return streamAnswer(0) })
	directory := t.TempDir()
	startReplicaOf(t, directory, primary.address, "", false)
	for _, decodedRequest := range waitForRequests(t, primary, 2) {
		if decodedRequest.operation != operationStream {
			t.Fatalf("the replica sent operation %d", decodedRequest.operation)
		}
	}
	for _, name := range []string{identityFile, synchronousStateFile} {
		if _, err := os.Stat(filepath.Join(directory, name)); err == nil {
			t.Errorf("the directory holds %s", name)
		}
	}
}

func TestASynchronousReplicaRefusesAReplyThatLacksTheThreeFields(t *testing.T) {
	primary := startScriptedPrimary(t, func(request) []byte { return streamAnswer(0) })
	directory := t.TempDir()
	startReplicaOf(t, directory, primary.address, "", true)
	waitForRequests(t, primary, 1)
	time.Sleep(200 * time.Millisecond)
	if _, found, _ := readSynchronousState(directory); found {
		t.Fatal("the replica recorded a state from a reply that lacks the fields")
	}
	// The replica reconnects after one second, so it sends a second request only after that.
	if got := primary.received(); len(got) != 1 {
		t.Fatalf("the replica sent %d requests within 200 ms of a refused reply", len(got))
	}
}

func TestASynchronousReplicaRefusesAStateAboveUpToDate(t *testing.T) {
	primary := startScriptedPrimary(t, func(request) []byte { return streamAnswer(0, 3, 0, 0, 0, 1, 0, 0, 0, 1) })
	directory := t.TempDir()
	startReplicaOf(t, directory, primary.address, "", true)
	waitForRequests(t, primary, 1)
	time.Sleep(200 * time.Millisecond)
	if _, found, _ := readSynchronousState(directory); found {
		t.Fatal("the replica recorded the state 3")
	}
}

func TestClientsTooFewReplicasThenUnconfirmedWrite(t *testing.T) {
	built := buildBinary(t)
	forEachClient(t, func(t *testing.T, dial dialer) {
		directory := t.TempDir()
		path := func(name string) string { return filepath.Join(directory, name) }
		const replicationPassword = "the replication password"
		for name, password := range map[string]string{"admin-hash": adminPassword, "replication-hash": replicationPassword} {
			hash, err := hashPassword(password)
			expectEqual(t, err, nil)
			expectEqual(t, os.WriteFile(path(name), []byte(hash+"\n"), 0o600), nil)
		}
		expectEqual(t, os.WriteFile(path("password"), []byte(replicationPassword+"\n"), 0o600), nil)
		newCertificate(t, directory)
		_, address := runBinary(t, built, "-data-directory", path("data"), "-admin-password-hash", path("admin-hash"),
			"-certificate", path("certificate.pem"), "-key", path("key.pem"), "-replication-password-hash", path("replication-hash"),
			"-synchronous-replicas", "1", "-synchronous-timeout", "1s")
		admin := mustDial(t, dial, address, path("certificate.pem"), "admin", adminPassword)
		var tooFew *client.TooFewReplicas
		err := admin.SetCredential("one", "the password of one")
		expectEqual(t, errors.As(err, &tooFew), true)
		replica, _ := runBinary(t, built, "-data-directory", path("replica"), "-admin-password-hash", path("admin-hash"),
			"-replica-of", address, "-replica-password-file", path("password"),
			"-replica-certificate-authority-file", path("certificate.pem"), "-replica-synchronous")
		for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			err := admin.SetCredential("one", "the password of one")
			if err == nil {
				break
			}
			expectStatus(t, err, statusTooFewReplicas)
			if time.Now().After(deadline) {
				t.Fatal("the replica stayed behind: ", err)
			}
		}
		one := mustDial(t, dial, address, path("certificate.pem"), "one", "the password of one")
		must(one.Put([]byte("confirmed"), []byte("1")))(t)
		expectEqual(t, replica.Process.Signal(syscall.SIGSTOP), nil)
		defer replica.Process.Signal(syscall.SIGCONT)
		_, err = one.Put([]byte("unconfirmed"), []byte("2"))
		var unconfirmed *client.UnconfirmedWrite
		if !errors.As(err, &unconfirmed) {
			t.Fatal("the put with a stopped replica answered ", err)
		}
		expectStatus(t, err, statusUnconfirmed)
		expectEqual(t, unconfirmed.Sequence, must(one.Sequence())(t))
		entry, _, err := one.Get([]byte("unconfirmed"))
		expectEqual(t, []any{entry, err}, []any{client.Entry{Key: []byte("unconfirmed"), Value: []byte("2"), Version: unconfirmed.Sequence, HasValue: true}, nil})
	})
}

// TestPromoteRefusesAReplicaThatMissedWritesOfARestartedPrimary stops a replica that is up to date, lets its
// primary commit without waiting for replicas, and promotes the replica.
func TestPromoteRefusesAReplicaThatMissedWritesOfARestartedPrimary(t *testing.T) {
	built := buildBinary(t)
	runningServer, address, client := startWaitingPrimary(t, 1)
	running := startReplicaOf(t, t.TempDir(), address, "", true)
	if err := writeSyncedFile(filepath.Join(running.directory, roleFile), os.O_EXCL, []byte(roleText)); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if state, _, err := readSynchronousState(running.directory); err == nil && state.state == store.UpToDate {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the replica never became up to date")
		}
	}
	client.must(t, statusOK, putRequest("held", "1"))
	running.stop()
	<-running.ended
	if err := running.store.Close(); err != nil {
		t.Fatal(err)
	}
	// A second server on the primary's store stands for a restart without -synchronous-replicas.
	_, restarted := serveStore(t, runningServer.store, nil, keepLimits)
	login(t, restarted, nil, "one", "one password").must(t, statusOK, putRequest("missed", "2"))
	if _, logged, status := run(t, built, "promote", "-data-directory", running.directory); status == 0 {
		t.Fatalf("promote accepted a replica that lacks an acknowledged write, and logged %q", logged)
	}
}
