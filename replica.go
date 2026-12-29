package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/varuniyer/diskey/store"
)

// roleFile is the name of the file that marks a data directory as a replica's, and roleText is its content, the text follower.
const (
	roleFile = "role"
	roleText = "follower\n"
)

// checkDirectoryRole checks the role of a data directory before the store opens it. A replica's directory holds
// the role file, a primary's directory holds none, and an empty directory becomes a replica's.
func checkDirectoryRole(data string, replicating bool) error {
	held, err := os.ReadFile(filepath.Join(data, roleFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if string(held) != roleText {
			return fmt.Errorf("%s holds %q, and a replica's role file holds %q", filepath.Join(data, roleFile), held, roleText)
		}
		if !replicating {
			return fmt.Errorf("%s is a replica's directory, so start the server with -replica-of", data)
		}
		return nil
	}
	if !replicating {
		return nil
	}
	entries, err := os.ReadDir(data)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s holds files and has no role file, so -replica-of takes an empty directory", data)
	}
	if err := writeSyncedFile(filepath.Join(data, roleFile), os.O_EXCL, []byte(roleText)); err != nil {
		return err
	}
	return syncDirectory(data)
}

// writeSyncedFile writes content to a file that flag opens and returns once the content is synced.
func writeSyncedFile(name string, flag int, content []byte) error {
	created, err := os.OpenFile(name, flag|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = created.Write(content)
	if err == nil {
		err = created.Sync()
	}
	if closed := created.Close(); err == nil {
		err = closed
	}
	return err
}

// syncDirectory syncs a directory, which makes the names in it durable.
func syncDirectory(directory string) error {
	opened, err := os.Open(directory)
	if err != nil {
		return err
	}
	err = opened.Sync()
	opened.Close()
	return err
}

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

// A replica copies a primary's log into its store, over plain TCP only on loopback, and records the last reply's size.
// With stopWhenCaughtUp it has no server, and its
// connection ends once it holds the commits of the first reply.
type replica struct {
	server                       *server
	store                        *store.Store
	address                      string
	name                         string
	password                     string
	encryption                   *tls.Config
	primarySequence, primarySize atomic.Uint64
	answered                     bool
	stopWhenCaughtUp             bool
}

// newReplica makes the replica of a primary at address. A host outside the loopback addresses needs TLS, and
// replicaCertificateAuthorityFile names the file of the primary's certificate authority, which stands in for the system's.
func newReplica(server *server, opened *store.Store, address, name, password, replicaCertificateAuthorityFile string) (*replica, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	replica := &replica{server: server, store: opened, address: address, name: name, password: password}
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

// A fatalError is a failure that another connection cannot repair.
type fatalError struct{ error }

// run connects to the primary again after each failure of the connection, and returns only a fatalError or
// when ctx ends. It logs the replica's lag once a minute.
func (replica *replica) run(ctx context.Context) error {
	go func() {
		for ticker := time.NewTicker(time.Minute); ; {
			select {
			case <-ticker.C:
				position, err := replica.store.LogPosition()
				if err == nil {
					log.Printf("The replica is at sequence %d and size %d. The primary was at sequence %d and size %d at its last reply.",
						position.Sequence, position.Size, replica.primarySequence.Load(), replica.primarySize.Load())
				}
			case <-ctx.Done():
				ticker.Stop()
				return
			}
		}
	}()
	for backoff := time.Second; ctx.Err() == nil; backoff = min(2*backoff, 30*time.Second) {
		replica.answered = false
		err := replica.connect(ctx)
		var fatal fatalError
		if errors.As(err, &fatal) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if replica.answered {
			backoff = time.Second
		}
		log.Printf("The replica's connection to %s ended: %v. It connects again in %v.", replica.address, err, backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
		}
	}
	return nil
}

// connect runs one connection to the primary until it fails.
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
		// A reply takes up to the primary's wait of 5 seconds and the time to send a chunk.
		socket.SetDeadline(time.Now().Add(2 * time.Minute))
		if _, err := socket.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...)); err != nil {
			return nil, err
		}
		reply, tooLarge, err := readFrame(reader, most, nil)
		if err == nil && (tooLarge || len(reply) == 0) {
			err = errors.New("the primary sent a reply that is empty or over its cap")
		}
		return reply, err
	}
	if reply, err := call(appendBytes(appendBytes([]byte{protocolVersion}, []byte(replica.name)), []byte(replica.password)), maxHelloBytes); err != nil {
		return err
	} else if reply[0] != statusOK {
		return fmt.Errorf("the primary answered the login with the status %d", reply[0])
	}
	var target *uint64
	var last answer
	for ctx.Err() == nil {
		position, err := replica.store.LogPosition()
		if err != nil {
			return fatalError{err}
		}
		// A reply's size ends at a marker, so a position there holds whole commits.
		if replica.stopWhenCaughtUp && target != nil && position.Sequence >= *target && last.segment == position.Segment && uint64(position.Size) >= last.size {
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
			return fatalError{fmt.Errorf("the replica holds %d bytes of segment %d at sequence %d, and the primary's segment %d holds %d bytes at sequence %d, which differ from a continuation of the replica's log",
				position.Size, position.Segment, position.Sequence, received.segment, received.size, received.sequence)}
		case store.LogTrimmed:
			// The primary keeps that checkpoint and the log after it while the connection lasts.
			checkpointCopy, err := replica.store.BeginCheckpointCopy()
			if err != nil {
				return fatalError{err}
			}
			for ctx.Err() == nil {
				received, err := replica.ask(call, checkpointSegment, uint64(checkpointCopy.Size()), nil)
				if err == nil && (received.state != store.LogData || len(received.data) == 0) {
					err = fatalError{fmt.Errorf("the primary answered state %d with %d bytes before the end of its checkpoint", received.state, len(received.data))}
				}
				if err == nil {
					if err = checkpointCopy.Append(received.data); err != nil {
						err = fatalError{err}
					}
				}
				if err != nil {
					checkpointCopy.Abort()
					return err
				}
				if uint64(checkpointCopy.Size()) >= received.size {
					if err := checkpointCopy.Finish(); err != nil {
						return fatalError{err}
					}
					if err := replica.reloadCredentials(); err != nil {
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
				return fatalError{err}
			}
			if err := replica.reloadCredentials(); err != nil {
				return fatalError{err}
			}
		}
	}
	return nil
}

// A backup's replica has no server, so it has no credentials to read again.
func (replica *replica) reloadCredentials() error {
	if replica.server == nil {
		return nil
	}
	return replica.server.reloadCredentials()
}

type answer struct {
	state    byte
	segment  uint32
	size     uint64
	sequence uint64
	data     []byte
}

// ask sends a stream request and reads the answer, and it records the primary's sequence and size.
func (replica *replica) ask(call func([]byte, uint32) ([]byte, error), segment uint32, offset uint64, tail []byte) (answer, error) {
	reply, err := call(streamRequest(segment, offset, tail), maxStreamReplyBytes)
	if err != nil {
		return answer{}, err
	}
	if reply[0] != statusOK {
		return answer{}, fmt.Errorf("the primary answered the stream request with the status %d", reply[0])
	}
	parsed := fields{rest: reply[1:], whole: true}
	received := answer{state: parsed.byte(), segment: parsed.uint32(), size: parsed.uint64(), sequence: parsed.uint64()}
	received.data = parsed.bytes()
	if !parsed.whole || len(parsed.rest) > 0 || received.state > store.LogDiverged {
		return answer{}, errors.New("the primary sent a stream reply of another shape than the protocol's")
	}
	replica.answered = true
	replica.primarySequence.Store(received.sequence)
	replica.primarySize.Store(received.size)
	return received, nil
}
