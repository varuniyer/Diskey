package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/varuniyer/diskey/store"
)

// A backup request gets a reply for each part of the backup. After the status, partFile holds a file's type in
// 1 byte and its number in 8, partData holds the next bytes of that file, and partEnd ends the backup.
const (
	partFile byte = iota + 1
	partData
	partEnd
)

// sendBackup answers a backup request with the replies that send writes, and it returns the error of a send, after
// which the connection cannot go on.
func (server *server) sendBackup(send func([]byte) error) error {
	select {
	case server.backups <- struct{}{}:
		defer func() { <-server.backups }()
	default:
		return send(append([]byte{statusInvalid}, "The server already sends as many backups as it can at once."...))
	}
	chunk := make([]byte, 2+server.limits.backupChunkBytes)
	chunk[0], chunk[1] = statusOK, partData
	var lost error
	err := server.store.SendBackup(func(kind byte, number uint64, content io.Reader) error {
		if lost = send(binary.BigEndian.AppendUint64([]byte{statusOK, partFile, kind}, number)); lost != nil {
			return lost
		}
		for {
			read, err := content.Read(chunk[2:])
			if read > 0 {
				if lost = send(chunk[:2+read]); lost != nil {
					return lost
				}
			}
			if err == io.EOF {
				return nil
			} else if err != nil {
				return err
			}
		}
	})
	if lost != nil {
		return lost
	}
	if err != nil {
		log.Printf("A network backup failed: %v", err)
		return send(refusal(err))
	}
	return send([]byte{statusOK, partEnd})
}

// backupFrom backs up the store of the server at address into the empty directory to. It first copies the store
// into a new directory beside to and then backs that copy up, so an interrupted backup leaves to without data.btree.
func backupFrom(ctx context.Context, address, password, certificateAuthorityFile, to string) (summary store.Summary, err error) {
	copied, err := os.MkdirTemp(filepath.Dir(filepath.Clean(to)), filepath.Base(to)+".partial-*")
	if err != nil {
		return summary, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(copied)) }()
	opened, err := store.Open(copied)
	if err != nil {
		return summary, err
	}
	err = copyStore(ctx, opened, address, password, certificateAuthorityFile)
	if err = errors.Join(err, opened.Close()); err != nil {
		return summary, err
	}
	return store.Backup(copied, to)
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

// encryptionFor returns the TLS configuration for the server at address, which is nil for plain TCP on loopback.
// A host outside the loopback addresses needs TLS, and certificateAuthorityFile names the file of the server's
// certificate authority, which stands in for the system's.
func encryptionFor(address, certificateAuthorityFile string) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if hostAddress, err := netip.ParseAddr(host); err == nil && hostAddress.IsLoopback() && certificateAuthorityFile == "" {
		return nil, nil
	}
	encryption := &tls.Config{ServerName: host}
	if certificateAuthorityFile != "" {
		content, err := os.ReadFile(certificateAuthorityFile)
		if err != nil {
			return nil, err
		}
		encryption.RootCAs = x509.NewCertPool()
		if !encryption.RootCAs.AppendCertsFromPEM(content) {
			return nil, fmt.Errorf("%s holds no certificate in PEM", certificateAuthorityFile)
		}
	}
	return encryption, nil
}

type streamReply struct {
	state    byte
	segment  uint32
	size     uint64
	sequence uint64
	data     []byte
}

// copyStore copies the server's store into the empty store opened, through at least the last commit of the first
// answer. Its deferred calls abort a partial checkpoint copy and close the connection before the store closes.
func copyStore(ctx context.Context, opened *store.Store, address, password, certificateAuthorityFile string) error {
	encryption, err := encryptionFor(address, certificateAuthorityFile)
	if err != nil {
		return err
	}
	socket, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return err
	}
	if encryption != nil {
		socket = tls.Client(socket, encryption)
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
		// A reply takes up to the time to send a chunk.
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
	if reply, err := call(appendBytes(appendBytes([]byte{protocolVersion}, []byte(backupName)), []byte(password)), maxHelloBytes); err != nil {
		return err
	} else if reply[0] != statusOK {
		return fmt.Errorf("the server answered the login with the status %d", reply[0])
	}
	ask := func(segment uint32, offset uint64, tail []byte) (received streamReply, err error) {
		reply, err := call(streamRequest(segment, offset, tail), maxStreamReplyBytes)
		if err != nil {
			return received, err
		}
		if reply[0] != statusOK {
			return received, fmt.Errorf("the server answered the stream request with the status %d", reply[0])
		}
		parsed := fields{rest: reply[1:], whole: true}
		received = streamReply{state: parsed.byte(), segment: parsed.uint32(), size: parsed.uint64(), sequence: parsed.uint64()}
		received.data = parsed.bytes()
		if !parsed.whole || len(parsed.rest) > 0 || received.state > store.LogDiverged {
			return received, errors.New("the server sent a stream reply of another shape than the protocol's")
		}
		return received, nil
	}
	var target *uint64
	var last streamReply
	for {
		position, err := opened.LogPosition()
		if err != nil {
			return err
		}
		// A reply's size ends at a marker, so a position there holds whole commits.
		if target != nil && position.Sequence >= *target && last.segment == position.Segment && uint64(position.Size) >= last.size {
			return nil
		}
		received, err := ask(position.Segment, uint64(position.Size), position.Tail)
		if err != nil {
			return errors.Join(ctx.Err(), err)
		}
		if target == nil {
			target = &received.sequence
		}
		last = received
		switch received.state {
		case store.LogDiverged:
			return fmt.Errorf("the copy holds %d bytes of segment %d at sequence %d, and the server's segment %d holds %d bytes at sequence %d, which differ from a continuation of the copy's log",
				position.Size, position.Segment, position.Sequence, received.segment, received.size, received.sequence)
		case store.LogTrimmed:
			// The server keeps that checkpoint and the log after it while the connection lasts.
			checkpointCopy, err := opened.BeginCheckpointCopy()
			if err != nil {
				return err
			}
			// A finished copy stays, and Abort removes a partial one.
			defer checkpointCopy.Abort()
			for {
				received, err := ask(checkpointSegment, uint64(checkpointCopy.Size()), nil)
				if err != nil {
					return errors.Join(ctx.Err(), err)
				}
				if received.state != store.LogData || len(received.data) == 0 {
					return fmt.Errorf("the server answered state %d with %d bytes before the end of its checkpoint", received.state, len(received.data))
				}
				if err := checkpointCopy.Append(received.data); err != nil {
					return err
				}
				if uint64(checkpointCopy.Size()) >= received.size {
					break
				}
			}
			if err := checkpointCopy.Finish(); err != nil {
				return err
			}
		default:
			if (store.LogRead{Segment: received.segment, Data: received.data}).AtEnd(position.Segment) {
				continue
			}
			if err := opened.AppendLog(received.segment, received.data); err != nil {
				return err
			}
		}
	}
}
