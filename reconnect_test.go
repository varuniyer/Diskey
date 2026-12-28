package main

import (
	"bufio"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

// TestAReplicaThatWasAnsweredConnectsAgainAfterASecond serves four connections, answers one stream request on
// each, and closes it.
func TestAReplicaThatWasAnsweredConnectsAgainAfterASecond(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	accepted := make(chan time.Time, 16)
	go func() {
		for {
			socket, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- time.Now()
			reader := bufio.NewReader(socket)
			for _, reply := range [][]byte{{statusOK}, streamAnswer(0)} {
				if _, _, err := readFrame(reader, maxRequestBytes, nil); err != nil {
					break
				}
				socket.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(reply))), reply...))
			}
			socket.Close()
		}
	}()
	startReplica(t, t.TempDir(), listener.Addr().String(), "")
	var previous time.Time
	for connection := range 4 {
		select {
		case at := <-accepted:
			if gap := at.Sub(previous); connection > 0 && gap > 1900*time.Millisecond {
				t.Fatalf("connection %d came %v after the one before", connection+1, gap)
			}
			previous = at
		case <-time.After(10 * time.Second):
			t.Fatalf("connection %d did not come", connection+1)
		}
	}
}
