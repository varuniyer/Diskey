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
	reader := bufio.NewReaderSize(socket, 64<<10)
	send := func(body []byte) error {
		socket.SetDeadline(time.Now().Add(2 * time.Minute))
		_, err := socket.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(body))), body...))
		return err
	}
	receive := func(most uint32) ([]byte, error) {
		// Each reply arrives within this time of the one before it.
		socket.SetDeadline(time.Now().Add(2 * time.Minute))
		reply, tooLarge, err := readFrame(reader, most, nil)
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err == nil && (tooLarge || len(reply) == 0) {
			err = errors.New("the server sent a reply that is empty or over its cap")
		}
		return reply, err
	}
	if err := send(appendBytes(appendBytes([]byte{protocolVersion}, []byte(backupName)), []byte(password))); err != nil {
		return err
	}
	if reply, err := receive(maxHelloBytes); err != nil {
		return err
	} else if reply[0] != statusOK {
		return fmt.Errorf("the server answered the login with the status %d", reply[0])
	}
	if err := send([]byte{operationBackup}); err != nil {
		return err
	}
	next := func() (part byte, body []byte, err error) {
		reply, err := receive(2 + backupChunkBytes)
		if err != nil {
			return 0, nil, err
		}
		if reply[0] != statusOK {
			return 0, nil, fmt.Errorf("the server answered the backup request with the status %d: %s", reply[0], reply[1:])
		}
		if len(reply) < 2 || reply[1] == 0 {
			return 0, nil, errors.New("the server sent a reply of another shape than the protocol's")
		}
		return reply[1], reply[2:], nil
	}
	part, body, err := next()
	for err == nil && part == partFile && len(body) == 9 {
		content := &partReader{next: next}
		if err := backup.Add(body[0], binary.BigEndian.Uint64(body[1:]), content); err != nil {
			return err
		}
		part, body = content.part, content.body
	}
	if err == nil && (part != partEnd || len(body) != 0) {
		err = errors.New("the server sent a reply of another shape than the protocol's")
	}
	return err
}

// A partReader reads one file of a backup from the data replies that next returns. It ends at the first reply of
// another part, which it keeps.
type partReader struct {
	next       func() (byte, []byte, error)
	data, body []byte
	part       byte
}

func (reader *partReader) Read(to []byte) (int, error) {
	for len(reader.data) == 0 {
		if reader.part != 0 {
			return 0, io.EOF
		}
		part, body, err := reader.next()
		if err != nil {
			return 0, err
		}
		if part == partData {
			reader.data = body
		} else {
			reader.part, reader.body = part, body
		}
	}
	read := copy(to, reader.data)
	reader.data = reader.data[read:]
	return read, nil
}
