package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/varuniyer/diskey/store"
)

// A backup request names a backup by its ID, which is empty for a new one, and states the offset to send from.
// After the status, partID holds the backup's ID, partFile holds the type of one of its files in 1 byte, the
// file's number in 8, and its size in 8, and partData holds the next bytes of the files, taken as one run.
const (
	partID byte = iota + 1
	partFile
	partData
)

// sendBackup answers a backup request with the replies that send writes, and it returns the error of a send, after
// which the connection cannot go on.
func (server *server) sendBackup(id []byte, offset uint64, send func([]byte) error) error {
	select {
	case server.backups <- struct{}{}:
		defer func() { <-server.backups }()
	default:
		return send(append([]byte{statusInvalid}, "The server already sends as many backups as it can at once."...))
	}
	failed := func(err error) error {
		log.Printf("A network backup failed: %v", err)
		return send(refusal(err))
	}
	snapshot, err := server.store.OpenBackup(id)
	if errors.Is(err, store.ErrBackupChanged) {
		return send(append([]byte{statusInvalid}, "The store has checkpointed since this backup started, so it cannot resume."...))
	} else if err != nil {
		return failed(err)
	}
	defer snapshot.Close()
	if offset >= uint64(snapshot.Size) {
		return send(append([]byte{statusInvalid}, "The backup ends before the offset."...))
	}
	if err := send(append([]byte{statusOK, partID}, snapshot.ID...)); err != nil {
		return err
	}
	for _, held := range snapshot.Files {
		if err := send(binary.BigEndian.AppendUint64(
			binary.BigEndian.AppendUint64([]byte{statusOK, partFile, held.Kind}, held.Number), uint64(held.Size))); err != nil {
			return err
		}
	}
	chunk := make([]byte, 2+server.limits.backupChunkBytes)
	chunk[0], chunk[1] = statusOK, partData
	for at := int64(offset); at < snapshot.Size; {
		piece := chunk[2:][:min(int64(server.limits.backupChunkBytes), snapshot.Size-at)]
		if _, err := snapshot.ReadAt(piece, at); err != nil {
			return failed(err)
		}
		if err := send(chunk[:2+len(piece)]); err != nil {
			return err
		}
		at += int64(len(piece))
	}
	return nil
}

// backupFrom backs up the store of the server at address into the empty directory to. to holds a store only when
// the whole backup arrived and verified.
func backupFrom(ctx context.Context, address, password, certificateAuthorityFile, to string) (summary store.Summary, err error) {
	backup, err := store.NewBackup(to)
	if err != nil {
		return summary, err
	}
	defer backup.Abort()
	if err := receiveBackup(ctx, backup, address, password, certificateAuthorityFile); err != nil {
		return summary, errors.Join(ctx.Err(), err)
	}
	return backup.Finish()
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

// receiveBackup adds the server's files to backup, which verifies them only in Finish.
func receiveBackup(ctx context.Context, backup *store.BackupWriter, address, password, certificateAuthorityFile string) error {
	encryption, err := encryptionFor(address, certificateAuthorityFile)
	if err != nil {
		return err
	}
	stream := &backupStream{ctx: ctx, address: address, password: password, encryption: encryption}
	defer stream.disconnect()
	if err := stream.connect(); err != nil {
		return err
	}
	for _, held := range stream.files {
		if err := backup.Add(held, stream); err != nil {
			return err
		}
	}
	return nil
}

// A backupStream reads the bytes of a server's backup, over as many connections as that takes. id, files, and size
// are the first connection's, and offset counts the bytes read.
type backupStream struct {
	ctx               context.Context
	address, password string
	encryption        *tls.Config
	id                []byte
	files             []store.BackupFile
	size, offset      int64
	socket            net.Conn
	replies           *bufio.Reader
	stopClosing       func() bool
	data              []byte
}

// A finalError is one that another connection would meet again.
type finalError struct{ error }

func (stream *backupStream) disconnect() {
	if stream.socket != nil {
		stream.stopClosing()
		stream.socket.Close()
		stream.socket = nil
	}
}

// Read reads on from offset. A connection that breaks makes way for another, which asks for the backup from there,
// until one is refused or ctx ends.
func (stream *backupStream) Read(to []byte) (int, error) {
	if stream.offset == stream.size {
		return 0, io.EOF
	}
	for len(stream.data) == 0 {
		var err error
		if stream.socket != nil {
			var part byte
			var body []byte
			if part, body, err = stream.next(); err == nil {
				err = stream.take(part, body)
			}
			if err == nil {
				continue
			}
		} else if err = stream.connect(); err == nil {
			continue
		}
		if errors.As(err, new(finalError)) || errors.As(err, new(*tls.CertificateVerificationError)) || stream.ctx.Err() != nil {
			return 0, err
		}
		if stream.socket != nil {
			log.Printf("The connection broke, so the backup reconnects after %d of %d bytes: %v", stream.offset, stream.size, err)
			stream.disconnect()
			continue
		}
		select {
		case <-stream.ctx.Done():
			return 0, err
		case <-time.After(time.Second):
		}
	}
	read := copy(to, stream.data)
	stream.data, stream.offset = stream.data[read:], stream.offset+int64(read)
	return read, nil
}

// send writes a frame, which has 2 minutes to leave.
func (stream *backupStream) send(body []byte) error {
	stream.socket.SetDeadline(time.Now().Add(2 * time.Minute))
	_, err := stream.socket.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...))
	return err
}

// receive reads a reply, which arrives within 2 minutes of the one before it.
func (stream *backupStream) receive(most uint32) ([]byte, error) {
	stream.socket.SetDeadline(time.Now().Add(2 * time.Minute))
	reply, tooLarge, err := readFrame(stream.replies, most, nil)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	if err == nil && (tooLarge || len(reply) == 0) {
		err = finalError{errors.New("the server sent a reply that is empty or over its cap")}
	}
	return reply, err
}

var errBackupShape = finalError{errors.New("the server sent a reply of another shape than the protocol's")}

func (stream *backupStream) next() (part byte, body []byte, err error) {
	reply, err := stream.receive(2 + backupChunkBytes)
	if err != nil {
		return 0, nil, err
	}
	if reply[0] != statusOK {
		return 0, nil, finalError{fmt.Errorf("the server answered the backup request with the status %d: %s", reply[0], reply[1:])}
	}
	if len(reply) < 2 {
		return 0, nil, errBackupShape
	}
	return reply[1], reply[2:], nil
}

func (stream *backupStream) take(part byte, body []byte) error {
	if part != partData || len(body) == 0 || int64(len(body)) > stream.size-stream.offset {
		return errBackupShape
	}
	stream.data = body
	return nil
}

func (stream *backupStream) connect() (err error) {
	socket, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(stream.ctx, "tcp", stream.address)
	if err != nil {
		return err
	}
	if stream.encryption != nil {
		socket = tls.Client(socket, stream.encryption)
	}
	stream.socket, stream.replies = socket, bufio.NewReaderSize(socket, 64<<10)
	stream.stopClosing = context.AfterFunc(stream.ctx, func() { socket.Close() })
	defer func() {
		if err != nil {
			stream.disconnect()
		}
	}()
	if err := stream.send(appendBytes(appendBytes([]byte{protocolVersion}, []byte(backupName)), []byte(stream.password))); err != nil {
		return err
	}
	if reply, err := stream.receive(maxHelloBytes); err != nil {
		return err
	} else if reply[0] != statusOK {
		return finalError{fmt.Errorf("the server answered the login with the status %d", reply[0])}
	}
	if err := stream.send(binary.BigEndian.AppendUint64(appendBytes([]byte{operationBackup}, stream.id), uint64(stream.offset))); err != nil {
		return err
	}
	part, id, err := stream.next()
	if err != nil {
		return err
	}
	if part != partID || len(id) == 0 || stream.id != nil && !bytes.Equal(id, stream.id) {
		return errBackupShape
	}
	var files []store.BackupFile
	var size int64
	part, body, err := stream.next()
	for ; err == nil && part == partFile; part, body, err = stream.next() {
		if len(body) != 17 {
			return errBackupShape
		}
		held := store.BackupFile{Kind: body[0], Number: binary.BigEndian.Uint64(body[1:]), Size: int64(binary.BigEndian.Uint64(body[9:]))}
		if held.Size < 0 || held.Size > math.MaxInt64-size {
			return errBackupShape
		}
		files, size = append(files, held), size+held.Size
	}
	if err != nil {
		return err
	}
	if stream.id == nil {
		stream.id, stream.files, stream.size = bytes.Clone(id), files, size
	} else if !slices.Equal(files, stream.files) {
		return errBackupShape
	}
	return stream.take(part, body)
}
