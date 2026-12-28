package main

import (
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
)

// The universe of the read-set tests is the accounts acct/0 to acct/7, which hold decimal balances, and the
// key n, which holds the number of accounts. A transfer keeps the sum of the balances, and an opening or a
// closing of an account keeps the sum and keeps n equal to the number of accounts.
const (
	accountCount   = 8
	universeKeys   = accountCount + 1
	openedAccounts = 6
	initialBalance = 100
)

// accountKey returns the key of an account. The keys of the accounts sort in the order of the accounts.
func accountKey(account int) string {
	if account == accountCount {
		return "n"
	}
	return fmt.Sprint("acct/", account)
}

// An observation is one read of a transaction. A point read holds the key's account, whether it was found, its
// value, and its version. A range read holds the accounts from first to last, exclusive, with the sequence
// number it was read at and either the listing it returned or, for a count, the number it returned.
type observation struct {
	onRange, isCount bool
	account          int
	found            bool
	value            string
	version          uint64
	first, last      int
	since            uint64
	values           [universeKeys]string
	present          [universeKeys]bool
	count            int
}

// condition returns the condition of the read set that this read adds. A range condition with an empty end
// reaches the end of the project's keys, which a read that includes n uses.
func (observed observation) condition() condition {
	switch {
	case observed.onRange:
		var end []byte
		if observed.last < universeKeys {
			end = []byte(accountKey(observed.last))
		}
		return condition{key: []byte(accountKey(observed.first)), end: end, onRange: true, since: observed.since}
	case observed.found:
		return condition{key: []byte(accountKey(observed.account)), version: observed.version}
	}
	return condition{key: []byte(accountKey(observed.account)), absent: true}
}

// An accountWrite is one effect of a transaction on an account.
type accountWrite struct {
	account int
	value   string
	deleted bool
}

// A transaction holds what a client did in one transaction: its reads, its writes, and the commit's outcome. sent and
// returned are the times of the commit's request and reply.
type transactionResult struct {
	reads          []observation
	writes         []accountWrite
	applied        bool
	sequence       uint64
	sent, returned int64
}

// A transactionClient runs the transactions of one connection.
type transactionClient struct {
	t       testing.TB
	c       *testClient
	random  *rand.Rand
	started time.Time
}

func (client *transactionClient) fail(format string, arguments ...any) bool {
	client.t.Errorf(format, arguments...)
	return false
}

func (client *transactionClient) readPoint(account int) (observation, bool) {
	reply, err := client.c.call(getRequest(accountKey(account)))
	if err != nil || len(reply) == 0 || reply[0] != statusOK {
		return observation{}, client.fail("a get of %s answered %q, %v", accountKey(account), reply, err)
	}
	frameFields := fields{rest: reply[1:], whole: true}
	observed := observation{account: account, found: frameFields.byte() == 1}
	if observed.found {
		observed.version = frameFields.uint64()
		frameFields.byte()
		observed.value = string(frameFields.bytes())
	}
	return observed, true
}

// readRange reads the accounts from first to last, exclusive, in one range scan.
func (client *transactionClient) readRange(first, last int) (observation, bool) {
	end := ""
	if last < universeKeys {
		end = accountKey(last)
	}
	reply, err := client.c.call(rangeScanRequest(accountKey(first), end, 0, "", everything))
	if err != nil || len(reply) == 0 || reply[0] != statusOK {
		return observation{}, client.fail("a range scan answered %q, %v", reply, err)
	}
	frameFields := fields{rest: reply[1:], whole: true}
	observed := observation{onRange: true, first: first, last: last, since: frameFields.uint64()}
	frameFields.byte()
	for range frameFields.uint32() {
		key := string(frameFields.bytes())
		frameFields.uint64()
		value := string(frameFields.bytes())
		for account := range universeKeys {
			if accountKey(account) == key {
				observed.present[account], observed.values[account] = true, value
			}
		}
	}
	return observed, true
}

// readCount counts the keys of the accounts, which the Sequence request and the count request answer as pipelined requests.
func (client *transactionClient) readCount() (observation, bool) {
	if client.c.send([]byte{operationSequence}) != nil || client.c.send(countRequest("acct/", groupingNone, 0)) != nil {
		return observation{}, client.fail("a send failed")
	}
	sequence, err := client.c.receive()
	counted, countErr := client.c.receive()
	if err != nil || countErr != nil || len(sequence) != 9 || sequence[0] != statusOK || len(counted) != 9 || counted[0] != statusOK {
		return observation{}, client.fail("the sequence and the count answered %q and %q, %v, %v", sequence, counted, err, countErr)
	}
	sequenceFields, countFields := fields{rest: sequence[1:], whole: true}, fields{rest: counted[1:], whole: true}
	return observation{onRange: true, isCount: true, first: 0, last: accountCount, since: sequenceFields.uint64(), count: int(countFields.uint64())}, true
}

// commit sends the transaction's read set and writes and returns the transaction.
func (client *transactionClient) commit(reads []observation, writes []accountWrite) (transactionResult, bool) {
	var conditions []condition
	for _, observed := range reads {
		conditions = append(conditions, observed.condition())
	}
	var effects []effect
	for _, planned := range writes {
		if planned.deleted {
			effects = append(effects, effect{operation: effectDelete, key: []byte(accountKey(planned.account))})
		} else {
			effects = append(effects, effect{operation: effectPut, key: []byte(accountKey(planned.account)), value: []byte(planned.value)})
		}
	}
	made := transactionResult{reads: reads, writes: writes, sent: time.Since(client.started).Nanoseconds()}
	reply, err := client.c.call(transactionRequest(conditions, effects))
	made.returned = time.Since(client.started).Nanoseconds()
	if err != nil || len(reply) == 0 || reply[0] > statusRefused {
		return made, client.fail("a transaction answered %q, %v", reply, err)
	}
	if made.applied = reply[0] == statusOK; made.applied && len(writes) > 0 {
		frameFields := fields{rest: reply[1:], whole: true}
		made.sequence = frameFields.uint64()
	}
	return made, true
}

func balance(observed observation, account int) (int, bool) {
	value, found := observed.value, observed.found
	if observed.onRange {
		value, found = observed.values[account], observed.present[account]
	}
	if !found {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	return n, err == nil
}

// Each type of transaction reads a set of keys, and a type that writes keeps the sum of the balances.
const (
	transferByPoints = iota
	transferByRange
	openOrClose
	readAllByPoints
	readAllByCount
	transactionTypes
)

// run makes one transaction of a type, and reports false when a request failed.
func (client *transactionClient) run(transactionType int) (transactionResult, bool) {
	switch transactionType {
	case transferByPoints:
		from, to := client.random.IntN(accountCount), client.random.IntN(accountCount)
		fromRead, ok := client.readPoint(from)
		if !ok {
			return transactionResult{}, false
		}
		toRead, ok := client.readPoint(to)
		if !ok {
			return transactionResult{}, false
		}
		reads := []observation{fromRead, toRead}
		have, found := balance(fromRead, 0)
		if _, there := balance(toRead, 0); from == to || !found || !there || have == 0 {
			return client.commit(reads, nil)
		}
		amount := 1 + client.random.IntN(have)
		other, _ := balance(toRead, 0)
		return client.commit(reads, []accountWrite{{account: from, value: fmt.Sprint(have - amount)}, {account: to, value: fmt.Sprint(other + amount)}})
	case transferByRange:
		first, last := client.random.IntN(accountCount), 1+client.random.IntN(accountCount)
		if first >= last {
			first, last = 0, accountCount
		}
		observed, ok := client.readRange(first, last)
		if !ok {
			return transactionResult{}, false
		}
		from, to := first+client.random.IntN(last-first), first+client.random.IntN(last-first)
		have, found := balance(observed, from)
		other, there := balance(observed, to)
		if from == to || !found || !there || have == 0 {
			return client.commit([]observation{observed}, nil)
		}
		amount := 1 + client.random.IntN(have)
		return client.commit([]observation{observed}, []accountWrite{{account: from, value: fmt.Sprint(have - amount)}, {account: to, value: fmt.Sprint(other + amount)}})
	case openOrClose:
		total, ok := client.readPoint(accountCount)
		if !ok {
			return transactionResult{}, false
		}
		observed, ok := client.readRange(0, accountCount)
		if !ok {
			return transactionResult{}, false
		}
		reads := []observation{total, observed}
		var open, closed []int
		for account := range accountCount {
			if observed.present[account] {
				open = append(open, account)
			} else {
				closed = append(closed, account)
			}
		}
		count := len(open)
		if !total.found || total.value != fmt.Sprint(count) || count == 0 {
			return client.commit(reads, nil)
		}
		other := open[client.random.IntN(count)]
		held, _ := balance(observed, other)
		if len(closed) == 0 || count > 2 && client.random.IntN(2) == 0 {
			if count == 1 {
				return client.commit(reads, nil)
			}
			gone := open[client.random.IntN(count)]
			for gone == other {
				gone = open[client.random.IntN(count)]
			}
			moved, _ := balance(observed, gone)
			return client.commit(reads, []accountWrite{{account: gone, deleted: true}, {account: other, value: fmt.Sprint(held + moved)}, {account: accountCount, value: fmt.Sprint(count - 1)}})
		}
		made := closed[client.random.IntN(len(closed))]
		half := held / 2
		return client.commit(reads, []accountWrite{{account: made, value: fmt.Sprint(half)}, {account: other, value: fmt.Sprint(held - half)}, {account: accountCount, value: fmt.Sprint(count + 1)}})
	case readAllByPoints:
		var reads []observation
		for _, account := range client.random.Perm(universeKeys) {
			observed, ok := client.readPoint(account)
			if !ok {
				return transactionResult{}, false
			}
			reads = append(reads, observed)
		}
		return client.commit(reads, nil)
	}
	observed, ok := client.readCount()
	if !ok {
		return transactionResult{}, false
	}
	return client.commit([]observation{observed}, nil)
}

// The put makes each call a write, so the primary checks the read set and the replica refuses it.
func commitReadSet(t *testing.T, client *testClient, conditions []condition) byte {
	t.Helper()
	reply, err := client.call(transactionRequest(conditions, []effect{{operation: effectPut, key: []byte("result"), value: []byte("done")}}))
	if err != nil || len(reply) == 0 {
		t.Fatalf("a transaction answered %q, %v", reply, err)
	}
	return reply[0]
}

// TestAReadSetFromAReplicaIsCheckedAtThePrimary reads from a replica that holds the history up to one
// sequence number, changes keys on the primary after that number, and requires the primary to refuse
// exactly the conditions that name a change after the replica's sequence.
func TestAReadSetFromAReplicaIsCheckedAtThePrimary(t *testing.T) {
	_, address := startPrimary(t, nil, keepLimits)
	client := newProject(t, address, nil, "one")
	for _, key := range []string{"a", "b", "c", "d"} {
		client.must(t, statusOK, putRequest(key, "first"))
	}
	client.must(t, statusOK, deleteRequest("d"))
	running := startReplica(t, t.TempDir(), address, "")
	last := client.must(t, statusOK, putRequest("e", "first")).uint64()
	running.waitFor(t, last)
	reader := login(t, running.address, nil, "one", "one password")
	_, versionOfA, _ := reader.get(t, "a")
	_, sequence := reader.rangeScan(t, "a", "e", 0, "", everything)
	if replicaSequence := reader.sequence(t); replicaSequence != sequence || sequence != last {
		t.Fatalf("the replica's sequence is %d, its range scan carries %d, and the primary's last commit is %d", replicaSequence, sequence, last)
	}
	// The replica stops replicating, so it serves its state while the primary moves on.
	running.stop()
	client.must(t, statusOK, putRequest("a", "second"))
	client.must(t, statusOK, deleteRequest("c"))
	client.must(t, statusOK, putRequest("d", "again"))
	for _, test := range []struct {
		name       string
		conditions []condition
		status     byte
	}{
		{"a key whose version changed", []condition{{key: []byte("a"), version: versionOfA}}, statusRefused},
		{"a range holding a changed key", []condition{{key: []byte("a"), end: []byte("b"), onRange: true, since: sequence}}, statusRefused},
		{"a range holding a deleted key", []condition{{key: []byte("c"), end: []byte("d"), onRange: true, since: sequence}}, statusRefused},
		{"a range holding a key that was absent and put again", []condition{{key: []byte("d"), end: []byte("e"), onRange: true, since: sequence}}, statusRefused},
		{"a range without a changed key", []condition{{key: []byte("b"), end: []byte("c"), onRange: true, since: sequence}}, statusOK},
		{"a range above the changes", []condition{{key: []byte("e"), end: []byte("f"), onRange: true, since: sequence}}, statusOK},
	} {
		if status := commitReadSet(t, client, test.conditions); status != test.status {
			t.Errorf("%s: the primary answered %d and the test expects %d", test.name, status, test.status)
		}
	}
	if status := commitReadSet(t, reader, []condition{{key: []byte("b"), end: []byte("c"), onRange: true, since: sequence}}); status != statusReplica {
		t.Errorf("the replica answered a transaction with %d", status)
	}
}

func checkTotals(values map[string]string) error {
	sum, accounts, counted := 0, 0, -1
	for key, text := range values {
		value, err := strconv.Atoi(text)
		if err != nil || value < 0 {
			return fmt.Errorf("%s holds %q", key, text)
		}
		if key == accountKey(accountCount) {
			counted = value
		} else {
			sum, accounts = sum+value, accounts+1
		}
	}
	if sum != openedAccounts*initialBalance || accounts != counted {
		return fmt.Errorf("the balances hold %d in %d accounts, and n holds %d", sum, accounts, counted)
	}
	return nil
}

// TestConcurrentTransfersKeepTheTotal requires the invariants at every committed read-only transaction and at the end.
func TestConcurrentTransfersKeepTheTotal(t *testing.T) {
	const clients, writesOfEach = 16, 25
	_, address := startServer(t, nil, keepLimits)
	setup := newProject(t, address, nil, "one")
	for account := range openedAccounts {
		setup.must(t, statusOK, putRequest(accountKey(account), fmt.Sprint(initialBalance)))
	}
	setup.must(t, statusOK, putRequest(accountKey(accountCount), fmt.Sprint(openedAccounts)))
	var mutex sync.Mutex
	applied, refused, readOnlyTransactions := map[int]int{}, 0, 0
	var running sync.WaitGroup
	started := time.Now()
	for clientNumber := range clients {
		client := &transactionClient{t: t, c: login(t, address, nil, "one", "one password"), random: rand.New(rand.NewPCG(uint64(clientNumber), 3)), started: started}
		running.Go(func() {
			for written := 0; written < writesOfEach; {
				transactionType := client.random.IntN(transactionTypes)
				done, ok := client.run(transactionType)
				if !ok {
					return
				}
				mutex.Lock()
				switch {
				case !done.applied:
					refused++
				case len(done.writes) > 0:
					written++
					applied[transactionType]++
				case transactionType == readAllByPoints:
					readOnlyTransactions++
					values := map[string]string{}
					for _, observed := range done.reads {
						if observed.found {
							values[accountKey(observed.account)] = observed.value
						}
					}
					if err := checkTotals(values); err != nil {
						t.Errorf("a committed read-only transaction broke the invariants: %v", err)
					}
				}
				mutex.Unlock()
			}
		})
	}
	running.Wait()
	// A read-only transaction that runs alone always commits, so the check below holds whatever the clients did.
	alone := &transactionClient{t: t, c: login(t, address, nil, "one", "one password"), random: rand.New(rand.NewPCG(clients, 3)), started: started}
	if done, ok := alone.run(readAllByPoints); !ok || !done.applied {
		t.Fatal("a read-only transaction with no other client running was refused")
	}
	readOnlyTransactions++
	values := map[string]string{}
	listed := setup.scan(t, "", 0, "", everything)
	for i, key := range listed.keys {
		values[key] = listed.values[i]
	}
	if err := checkTotals(values); err != nil {
		t.Fatal(err)
	}
	if applied[transferByPoints] == 0 || applied[transferByRange] == 0 || applied[openOrClose] == 0 || readOnlyTransactions == 0 || refused == 0 {
		t.Fatalf("the clients applied %v transactions with writes and %d read-only transactions, and %d were refused", applied, readOnlyTransactions, refused)
	}
	t.Logf("The clients applied %v transactions with writes, committed %d read-only transactions, and met %d refusals.", applied, readOnlyTransactions, refused)
}

// A stateOfAccount is the model's state of one account: whether it holds a value, the value, and the sequence
// number of its last change, which is the version of a held value. A deletion is a change too.
type stateOfAccount struct {
	found     bool
	value     string
	changedAt uint64
}

// A storeState is the model's state of the universe and the highest sequence number of any change.
type storeState struct {
	states [universeKeys]stateOfAccount
	latest uint64
}

// A transactionInput is a call of the history: a transaction with the reads that it recorded and the
// writes that it sent, or, for a setup, the one put of an account.
type transactionInput struct {
	setup  bool
	reads  []observation
	writes []accountWrite
}

// A transactionOutput is the commit's reply. A refused transaction has applied false.
type transactionOutput struct {
	applied  bool
	sequence uint64
}

// stillCurrent reports whether a read still holds in a state: a point read sees the version it read or the
// absence it read, and a range read finds no change after its sequence number in the range.
func (observed observation) stillCurrent(held storeState) bool {
	if !observed.onRange {
		state := held.states[observed.account]
		return state.found == observed.found && (!observed.found || state.changedAt == observed.version)
	}
	for account := observed.first; account < observed.last; account++ {
		if held.states[account].changedAt > observed.since {
			return false
		}
	}
	return true
}

// consistent reports whether a read's result equals the state, which a still-current read does by its
// construction when the server is right.
func (observed observation) consistent(held storeState) bool {
	switch {
	case observed.isCount:
		count := 0
		for account := observed.first; account < observed.last; account++ {
			if held.states[account].found {
				count++
			}
		}
		return count == observed.count
	case observed.onRange:
		for account := observed.first; account < observed.last; account++ {
			if held.states[account].found != observed.present[account] || observed.present[account] && held.states[account].value != observed.values[account] {
				return false
			}
		}
		return true
	}
	return held.states[observed.account].found == observed.found && (!observed.found || held.states[observed.account].value == observed.value)
}

// readSetTransactionModel specifies read-set transactions. A transaction applies when each read is still current and consistent
// in the state at its commit, and then its writes take the commit's sequence number, and it is refused when some
// read is outdated. The verdict is exact, because the history stays within the deleted-key table's cap.
var readSetTransactionModel = porcupine.Model{
	Init: func() any { return storeState{} },
	Step: func(state, rawCall, rawAnswer any) (bool, any) {
		held, call, answer := state.(storeState), rawCall.(transactionInput), rawAnswer.(transactionOutput)
		if call.setup {
			planned := call.writes[0]
			if answer.sequence <= held.latest {
				return false, held
			}
			held.states[planned.account], held.latest = stateOfAccount{true, planned.value, answer.sequence}, answer.sequence
			return true, held
		}
		outdated := false
		for _, read := range call.reads {
			if !read.stillCurrent(held) {
				outdated = true
			} else if answer.applied && !read.consistent(held) {
				return false, held
			}
		}
		if !answer.applied {
			return outdated, held
		}
		if outdated {
			return false, held
		}
		if len(call.writes) == 0 {
			return true, held
		}
		if answer.sequence <= held.latest {
			return false, held
		}
		for _, planned := range call.writes {
			held.states[planned.account] = stateOfAccount{!planned.deleted, planned.value, answer.sequence}
		}
		held.latest = answer.sequence
		return true, held
	},
}

// runTransactions starts the clients, each of which makes the attempts of random types, and returns the
// history of the attempts and of the setup that came before them.
func runTransactions(t *testing.T, clients, attempts int) []porcupine.Operation {
	var history []porcupine.Operation
	_, address := startServer(t, nil, keepLimits)
	setup := newProject(t, address, nil, "one")
	started := time.Now()
	for account := range openedAccounts + 1 {
		value := fmt.Sprint(initialBalance)
		if account == openedAccounts {
			account, value = accountCount, fmt.Sprint(openedAccounts)
		}
		sent := time.Since(started).Nanoseconds()
		sequence := setup.must(t, statusOK, putRequest(accountKey(account), value)).uint64()
		history = append(history, porcupine.Operation{Input: transactionInput{setup: true, writes: []accountWrite{{account: account, value: value}}},
			Call: sent, Output: transactionOutput{applied: true, sequence: sequence}, Return: time.Since(started).Nanoseconds()})
	}
	var recording sync.Mutex
	var running sync.WaitGroup
	for clientNumber := range clients {
		connection := login(t, address, nil, "one", "one password")
		transactor := &transactionClient{t: t, c: connection, random: rand.New(rand.NewPCG(uint64(clientNumber), 11)), started: started}
		running.Go(func() {
			for range attempts {
				done, ok := transactor.run(transactor.random.IntN(transactionTypes))
				if !ok {
					return
				}
				recording.Lock()
				history = append(history, porcupine.Operation{ClientId: clientNumber, Input: transactionInput{reads: done.reads, writes: done.writes},
					Call: done.sent, Output: transactionOutput{applied: done.applied, sequence: done.sequence}, Return: done.returned})
				recording.Unlock()
			}
		})
	}
	running.Wait()
	return history
}

func TestConcurrentTransactionsAreSerializable(t *testing.T) {
	history := runTransactions(t, 8, 200)
	applied, refused, writing := 0, 0, 0
	for _, entry := range history {
		if answer := entry.Output.(transactionOutput); answer.applied {
			applied++
			writing += min(len(entry.Input.(transactionInput).writes), 1)
		} else {
			refused++
		}
	}
	if applied < 100 || refused < 20 || writing < 50 {
		t.Fatalf("the history holds %d applied transactions, %d of them with writes, and %d refused", applied, writing, refused)
	}
	if !porcupine.CheckOperations(readSetTransactionModel, history) {
		t.Fatal("the model refuses the history of the transactions")
	}
	t.Logf("The history holds %d applied transactions, %d of them with writes, and %d refused.", applied, writing, refused)
	// A history with one reply changed must fail, which shows that the model can refuse.
	flipped := func(change func(entry *porcupine.Operation) bool) bool {
		changed := append([]porcupine.Operation(nil), history...)
		for i := len(changed) - 1; i >= 0; i-- {
			if change(&changed[i]) {
				return porcupine.CheckOperations(readSetTransactionModel, changed)
			}
		}
		return true
	}
	if flipped(func(entry *porcupine.Operation) bool {
		call, answer := entry.Input.(transactionInput), entry.Output.(transactionOutput)
		if !answer.applied || len(call.reads) == 0 || call.reads[0].onRange || !call.reads[0].found {
			return false
		}
		call.reads = append([]observation(nil), call.reads...)
		call.reads[0].value += "0"
		entry.Input = call
		return true
	}) {
		t.Fatal("the model accepts a history in which an applied transaction read a value that differs from the value the store held")
	}
	// An applied transaction with writes that no other applied transaction with writes overlaps in time commits in a
	// state that no order of the history changes, so the model must find its reads still current and refuse its refusal.
	if flipped(func(entry *porcupine.Operation) bool {
		answer := entry.Output.(transactionOutput)
		if !answer.applied || len(entry.Input.(transactionInput).writes) == 0 || entry.Input.(transactionInput).setup {
			return false
		}
		for i := range history {
			other := history[i]
			if (other.ClientId != entry.ClientId || other.Call != entry.Call) && other.Output.(transactionOutput).applied &&
				len(other.Input.(transactionInput).writes) > 0 && other.Call < entry.Return && other.Return > entry.Call {
				return false
			}
		}
		entry.Output = transactionOutput{}
		return true
	}) {
		t.Fatal("the model accepts a history in which the last applied transaction with writes was refused")
	}
	if flipped(func(entry *porcupine.Operation) bool {
		answer := entry.Output.(transactionOutput)
		if answer.applied || len(entry.Input.(transactionInput).writes) == 0 {
			return false
		}
		entry.Output = transactionOutput{applied: true, sequence: 1 << 40}
		return true
	}) {
		t.Fatal("the model accepts a history in which the last refused transaction with writes was applied")
	}
}

// TestTransactionModelRefusesAnUnnecessaryRefusal checks the model on a history of one setup and one
// refused transaction whose read is still current, which no order of the history justifies.
func TestTransactionModelRefusesAnUnnecessaryRefusal(t *testing.T) {
	setup := porcupine.Operation{Input: transactionInput{setup: true, writes: []accountWrite{{account: 0, value: "1"}}},
		Call: 0, Output: transactionOutput{applied: true, sequence: 1}, Return: 1}
	refused := porcupine.Operation{ClientId: 1, Input: transactionInput{reads: []observation{{account: 0, found: true, value: "1", version: 1}}, writes: []accountWrite{{account: 0, value: "2"}}},
		Call: 2, Output: transactionOutput{}, Return: 3}
	if porcupine.CheckOperations(readSetTransactionModel, []porcupine.Operation{setup, refused}) {
		t.Fatal("the model accepts a refusal of a transaction whose reads were still current")
	}
	refused.Output = transactionOutput{applied: true, sequence: 2}
	if !porcupine.CheckOperations(readSetTransactionModel, []porcupine.Operation{setup, refused}) {
		t.Fatal("the model refuses an applied transaction whose reads were still current")
	}
}
