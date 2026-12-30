package main

import (
	"bufio"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"net"
	"sync"
	"time"
)

var jobKeyExchanges = []tls.CurveID{tls.X25519MLKEM768}

// A peer whose clock is up to an hour behind accepts the certificate.
func certify(template, issuer *x509.Certificate, key, signer *mldsa.PrivateKey, end time.Time) (*x509.Certificate, error) {
	template.SerialNumber, template.NotBefore, template.NotAfter = big.NewInt(1), time.Now().Add(-time.Hour), end
	template.BasicConstraintsValid = true
	encoded, err := x509.CreateCertificate(rand.Reader, template, issuer, key.Public(), signer)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(encoded)
}

func hasKey(certificate *x509.Certificate, hash [sha256.Size]byte) bool {
	key, isMLDSA := certificate.PublicKey.(*mldsa.PublicKey)
	return isMLDSA && hashOf(key) == hash
}

func (keys *jobsPortKeys) serverConfiguration() (*tls.Config, error) {
	template := &x509.Certificate{Subject: pkix.Name{CommonName: "diskey"}, KeyUsage: x509.KeyUsageDigitalSignature}
	// A job checks the server's key alone and passes over the certificate's dates.
	certificate, err := certify(template, template, keys.private, keys.private, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC))
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{certificate.Raw}, PrivateKey: keys.private}},
		// VerifyConnection makes the check, because the authority is known by its key's hash alone.
		ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13, CurvePreferences: jobKeyExchanges,
		VerifyConnection: func(state tls.ConnectionState) error {
			sent := state.PeerCertificates
			if len(sent) != 2 || !hasKey(sent[1], keys.peer) {
				return errors.New("a job sends its certificate and then the certificate of this server's authority")
			}
			if sent[0].PublicKeyAlgorithm != x509.MLDSA {
				return errors.New("a job's certificate must hold an ML-DSA key")
			}
			roots := x509.NewCertPool()
			roots.AddCert(sent[1])
			_, err := sent[0].Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
			return err
		},
	}, nil
}

// The server checks a certificate only when a connection starts, so each connection takes a new configuration.
func (keys *jobsPortKeys) clientConfiguration(job *mldsa.PrivateKey) (*tls.Config, error) {
	end := time.Now().Add(time.Hour)
	template := &x509.Certificate{Subject: pkix.Name{CommonName: "diskey job authority"}, KeyUsage: x509.KeyUsageCertSign, IsCA: true}
	authority, err := certify(template, template, keys.private, keys.private, end)
	if err != nil {
		return nil, err
	}
	certificate, err := certify(&x509.Certificate{Subject: pkix.Name{CommonName: "diskey job"}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, authority, job, keys.private, end)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{certificate.Raw, authority.Raw}, PrivateKey: job}},
		MinVersion:   tls.VersionTLS13, CurvePreferences: jobKeyExchanges,
		// The handshake proves that the server holds the certificate's key, and VerifyConnection knows that key by its hash.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if !hasKey(state.PeerCertificates[0], keys.peer) {
				return errors.New("the server holds another key than the one that the jobs' keys name")
			}
			return nil
		},
	}, nil
}

// open is keyed by the SHA-256 of a job's public key.
type jobConnections struct {
	changing sync.Mutex
	open     map[[sha256.Size]byte]net.Conn
}

// admit closes the job's earlier connection, because a job that lost its network leaves one behind that looks open.
func (jobs *jobConnections) admit(job [sha256.Size]byte, socket net.Conn, limit int) bool {
	jobs.changing.Lock()
	earlier, connected := jobs.open[job]
	admitted := connected || len(jobs.open) < limit
	if admitted {
		jobs.open[job] = socket
	}
	jobs.changing.Unlock()
	if connected {
		earlier.Close()
	}
	return admitted
}

// A later connection of the job may hold its place by the time an earlier one is released.
func (jobs *jobConnections) release(job [sha256.Size]byte, socket net.Conn) {
	jobs.changing.Lock()
	defer jobs.changing.Unlock()
	if jobs.open[job] == socket {
		delete(jobs.open, job)
	}
}

// A connection takes a job's place once its certificate passed, and until then it takes a handshake's.
func (server *server) serveJobs(listener net.Listener, configuration *tls.Config) error {
	jobs := jobConnections{open: map[[sha256.Size]byte]net.Conn{}}
	handshakes := make(chan struct{}, maxJobHandshakes)
	for {
		handshakes <- struct{}{}
		accepted, err := listener.Accept()
		if err != nil {
			return err
		}
		go func() {
			socket := tls.Server(accepted, configuration)
			defer socket.Close()
			socket.SetDeadline(time.Now().Add(server.limits.authenticationDeadline))
			err := socket.Handshake()
			<-handshakes
			if err != nil {
				return
			}
			// The assertion holds, because VerifyConnection ended the handshake of every other type of key.
			job := hashOf(socket.ConnectionState().PeerCertificates[0].PublicKey.(*mldsa.PublicKey))
			if !jobs.admit(job, socket, server.limits.maxJobs) {
				if _, _, err := readFrame(bufio.NewReader(socket), maxHelloBytes, nil); err == nil {
					socket.Write(appendBytes(nil, fmt.Appendf([]byte{statusInvalid}, "The server serves %d jobs, the most that it admits at once.", server.limits.maxJobs)))
				}
				return
			}
			defer jobs.release(job, socket)
			server.metrics.connections.Add(1)
			defer server.metrics.connections.Add(-1)
			server.serveConnection(socket, true)
		}()
	}
}
