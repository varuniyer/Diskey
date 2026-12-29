package main

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/varuniyer/diskey/store"
)

// checkpointSegment is the segment that a request names to read the image of a checkpoint.
const checkpointSegment = math.MaxUint32

// stream answers a replica's request for the log after its position, or for a part of a checkpoint. A request at the log's end waits up to
// the limit's streamWait for the next commit, so a replica that has caught up holds one open request.
func (server *server) stream(incomingRequest *request, retention *store.Retention) []byte {
	changed := server.store.Changed()
	read, err := server.readLog(incomingRequest, retention)
	if err == nil && read.State == store.LogData && read.AtEnd(incomingRequest.segment) {
		select {
		case <-changed:
		case <-time.After(server.limits.streamWait):
		}
		read, err = server.readLog(incomingRequest, retention)
	}
	if err != nil {
		return refusal(err)
	}
	reply := binary.BigEndian.AppendUint32([]byte{statusOK, read.State}, read.Segment)
	reply = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(reply, uint64(read.Size)), read.Sequence)
	return appendBytes(reply, read.Data)
}

// readLog reads the log or a checkpoint for a stream request while it holds one of the slots for chunks in memory.
func (server *server) readLog(incomingRequest *request, retention *store.Retention) (store.LogRead, error) {
	server.streamReads <- struct{}{}
	defer func() { <-server.streamReads }()
	offset := int64(incomingRequest.offset)
	if incomingRequest.offset > math.MaxInt64 {
		offset = -1
	}
	if incomingRequest.segment == checkpointSegment {
		return retention.ReadCheckpoint(offset, server.limits.streamChunkBytes)
	}
	retention.KeepSegments(incomingRequest.segment)
	return server.store.ReadLog(incomingRequest.segment, offset, incomingRequest.value, server.limits.streamChunkBytes)
}
