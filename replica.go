package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/varuniyer/diskey/store"
)

// readPasswordFile returns the password that a file holds up to its first line end. The file must be
// a regular file whose mode grants access to its owner alone.
func readPasswordFile(name string) (string, error) {
	fileInformation, err := os.Stat(name)
	if err != nil {
		return "", err
	}
	if !fileInformation.Mode().IsRegular() || fileInformation.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s must be a regular file with a mode of 0600 or tighter", name)
	}
	content, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	password, _, _ := strings.Cut(string(content), "\n")
	if password = strings.TrimRight(password, "\r"); password == "" {
		return "", fmt.Errorf("%s holds no password in its first line", name)
	}
	return password, nil
}

// A replica copies a server's log into its store for a network backup, over plain TCP only on loopback.
type replica struct {
	store      *store.Store
	address    string
	name       string
	password   string
	encryption *tls.Config
}

// newReplica makes the replica of the server at address. A host outside the loopback addresses needs TLS, and
// replicaCertificateAuthorityFile names the file of the server's certificate authority, which stands in for the system's.
func newReplica(opened *store.Store, address, name, password, replicaCertificateAuthorityFile string) (*replica, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	replica := &replica{store: opened, address: address, name: name, password: password}
	if hostAddress, err := netip.ParseAddr(host); err == nil && hostAddress.IsLoopback() && replicaCertificateAuthorityFile == "" {
		return replica, nil
	}
	replica.encryption = &tls.Config{ServerName: host}
	if replicaCertificateAuthorityFile != "" {
		certificateAuthorityFileContent, err := os.ReadFile(replicaCertificateAuthorityFile)
		if err != nil {
			return nil, err
		}
		replica.encryption.RootCAs = x509.NewCertPool()
		if !replica.encryption.RootCAs.AppendCertsFromPEM(certificateAuthorityFileContent) {
			return nil, fmt.Errorf("%s holds no certificate in PEM", replicaCertificateAuthorityFile)
		}
	}
	return replica, nil
}

// connect copies from the server until the store holds the commits of the first reply.
func (replica *replica) connect(ctx context.Context) error {
	socket, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", replica.address)
	if err != nil {
		return err
	}
	if replica.encryption != nil {
		socket = tls.Client(socket, replica.encryption)
	}
	defer socket.Close()
	stopped := make(chan struct{})
	defer close(stopped)
	go func() {
		select {
		case <-ctx.Done():
			socket.Close()
		case <-stopped:
		}
	}()
	reader := bufio.NewReaderSize(socket, 1<<20)
	call := func(body []byte, most uint32) ([]byte, error) {
		// A reply takes up to the server's wait of 5 seconds and the time to send a chunk.
		socket.SetDeadline(time.Now().Add(2 * time.Minute))
		if _, err := socket.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...)); err != nil {
			return nil, err
		}
		reply, tooLarge, err := readFrame(reader, most, nil)
		if err == nil && (tooLarge || len(reply) == 0) {
			err = errors.New("the server sent a reply that is empty or over its cap")
		}
		return reply, err
	}
	if reply, err := call(appendBytes(appendBytes([]byte{protocolVersion}, []byte(replica.name)), []byte(replica.password)), maxHelloBytes); err != nil {
		return err
	} else if reply[0] != statusOK {
		return fmt.Errorf("the server answered the login with the status %d", reply[0])
	}
	var target *uint64
	var last answer
	for ctx.Err() == nil {
		position, err := replica.store.LogPosition()
		if err != nil {
			return err
		}
		// A reply's size ends at a marker, so a position there holds whole commits.
		if target != nil && position.Sequence >= *target && last.segment == position.Segment && uint64(position.Size) >= last.size {
			return nil
		}
		received, err := replica.ask(call, position.Segment, uint64(position.Size), position.Tail)
		if err != nil {
			return err
		}
		if target == nil {
			target = &received.sequence
		}
		last = received
		switch received.state {
		case store.LogDiverged:
			return fmt.Errorf("the replica holds %d bytes of segment %d at sequence %d, and the server's segment %d holds %d bytes at sequence %d, which differ from a continuation of the replica's log",
				position.Size, position.Segment, position.Sequence, received.segment, received.size, received.sequence)
		case store.LogTrimmed:
			// The server keeps that checkpoint and the log after it while the connection lasts.
			checkpointCopy, err := replica.store.BeginCheckpointCopy()
			if err != nil {
				return err
			}
			for ctx.Err() == nil {
				received, err := replica.ask(call, checkpointSegment, uint64(checkpointCopy.Size()), nil)
				if err == nil && (received.state != store.LogData || len(received.data) == 0) {
					err = fmt.Errorf("the server answered state %d with %d bytes before the end of its checkpoint", received.state, len(received.data))
				}
				if err == nil {
					err = checkpointCopy.Append(received.data)
				}
				if err != nil {
					checkpointCopy.Abort()
					return err
				}
				if uint64(checkpointCopy.Size()) >= received.size {
					if err := checkpointCopy.Finish(); err != nil {
						return err
					}
					break
				}
			}
			// The context's end leaves a partial copy, which Abort removes. A finished copy stays.
			checkpointCopy.Abort()
		default:
			if (store.LogRead{Segment: received.segment, Data: received.data}).AtEnd(position.Segment) {
				continue
			}
			if err := replica.store.AppendLog(received.segment, received.data); err != nil {
				return err
			}
		}
	}
	return nil
}

type answer struct {
	state    byte
	segment  uint32
	size     uint64
	sequence uint64
	data     []byte
}

func (replica *replica) ask(call func([]byte, uint32) ([]byte, error), segment uint32, offset uint64, tail []byte) (answer, error) {
	reply, err := call(streamRequest(segment, offset, tail), maxStreamReplyBytes)
	if err != nil {
		return answer{}, err
	}
	if reply[0] != statusOK {
		return answer{}, fmt.Errorf("the server answered the stream request with the status %d", reply[0])
	}
	parsed := fields{rest: reply[1:], whole: true}
	received := answer{state: parsed.byte(), segment: parsed.uint32(), size: parsed.uint64(), sequence: parsed.uint64()}
	received.data = parsed.bytes()
	if !parsed.whole || len(parsed.rest) > 0 || received.state > store.LogDiverged {
		return answer{}, errors.New("the server sent a stream reply of another shape than the protocol's")
	}
	return received, nil
}
