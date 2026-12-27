package main

import (
	"testing"
	"time"
)

func TestAHeldSnapshotExpiresAndFreesItsSlot(t *testing.T) {
	runningServer, address := startServer(t, nil, func(serverLimits *limits) { serverLimits.snapshotLifetime = 200 * time.Millisecond })
	client := newProject(t, address, nil, "one")
	client.must(t, statusOK, putRequest("a", "old"))
	client.must(t, statusOK, []byte{operationHoldSnapshot})
	client.must(t, statusOK, putRequest("a", "new"))
	if value, _, _ := client.get(t, "a"); value != "old" {
		t.Fatalf("the held snapshot reads %q", value)
	}
	for start := time.Now(); len(runningServer.snapshots) > 0; time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the snapshot's slot stays taken")
		}
	}
	client.must(t, statusInvalid, getRequest("a"))
	client.must(t, statusOK, []byte{operationReleaseSnapshot})
	if value, _, _ := client.get(t, "a"); value != "new" {
		t.Fatalf("after the release the key reads %q", value)
	}
}

func TestTheServerHoldsAtMostItsSnapshots(t *testing.T) {
	runningServer, address := startServer(t, nil, keepLimits)
	newProject(t, address, nil, "one")
	for range maxSnapshots {
		client := login(t, address, nil, "one", "one password")
		// A second hold on a connection replaces its snapshot, so it takes no further slot.
		client.must(t, statusOK, []byte{operationHoldSnapshot})
		client.must(t, statusOK, []byte{operationHoldSnapshot})
	}
	login(t, address, nil, "one", "one password").must(t, statusInvalid, []byte{operationHoldSnapshot})
	if len(runningServer.snapshots) != maxSnapshots {
		t.Fatalf("the server holds %d snapshots", len(runningServer.snapshots))
	}
}
