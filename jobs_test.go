package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varuniyer/Diskey/client"
)

// newJob returns the TLS configuration of a job with a key of its own.
func newJob(t *testing.T, keys *jobsPortKeys) *tls.Config {
	t.Helper()
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	configuration, err := keys.clientConfiguration(key)
	if err != nil {
		t.Fatal(err)
	}
	return configuration
}

// startJobsServer starts a server that holds the project one, and returns the address of its port for jobs.
func startJobsServer(t *testing.T, keys *jobsPortKeys, adjust func(*limits)) string {
	t.Helper()
	runningServer, address := startServer(t, nil, adjust)
	newProject(t, address, nil, "one")
	configuration, err := keys.serverConfiguration()
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go runningServer.serveJobs(listener, configuration)
	return listener.Addr().String()
}

func TestAJobsConnectionIsPostQuantum(t *testing.T) {
	serverKeys, keys, _ := newJobKeys(t)
	job := login(t, startJobsServer(t, serverKeys, keepLimits), newJob(t, keys), "one", "one password")
	job.must(t, statusOK, putRequest("k", "v"))
	state := job.socket.(*tls.Conn).ConnectionState()
	if state.CurveID != tls.X25519MLKEM768 || state.PeerCertificates[0].PublicKeyAlgorithm != x509.MLDSA || state.PeerCertificates[0].SignatureAlgorithm != x509.MLDSA65 {
		t.Fatalf("the connection took the key exchange %v and a server certificate with a key of %v under %v", state.CurveID, state.PeerCertificates[0].PublicKeyAlgorithm, state.PeerCertificates[0].SignatureAlgorithm)
	}
}

func TestThePortForJobsRefusesEveryOtherClient(t *testing.T) {
	serverKeys, keys, _ := newJobKeys(t)
	address := startJobsServer(t, serverKeys, keepLimits)
	changed := func(change func(*tls.Config)) *tls.Config {
		configuration := newJob(t, keys)
		change(configuration)
		return configuration
	}
	_, otherKeys, _ := newJobKeys(t)
	authority, err := x509.ParseCertificate(newJob(t, keys).Certificates[0].Certificate[1])
	if err != nil {
		t.Fatal(err)
	}
	classicalKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signed := func(public, private any, signer *mldsa.PrivateKey, start, end time.Time) func(*tls.Config) {
		return func(configuration *tls.Config) {
			issuer := *authority
			issuer.PublicKey = signer.Public()
			certificate, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: start, NotAfter: end,
				ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}, &issuer, public, signer)
			if err != nil {
				t.Fatal(err)
			}
			configuration.Certificates = []tls.Certificate{{Certificate: [][]byte{certificate, authority.Raw}, PrivateKey: private}}
		}
	}
	jobKey, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	login(t, address, changed(signed(jobKey.Public(), jobKey, keys.private, now.Add(-time.Hour), now.Add(time.Hour))), "one", "one password")
	for name, configuration := range map[string]*tls.Config{
		"without a certificate":               changed(func(c *tls.Config) { c.Certificates = nil }),
		"under another authority":             newJob(t, &jobsPortKeys{otherKeys.private, keys.peer}),
		"with an ECDSA key":                   changed(signed(&classicalKey.PublicKey, classicalKey, keys.private, now.Add(-time.Hour), now.Add(time.Hour))),
		"with an expired certificate":         changed(signed(jobKey.Public(), jobKey, keys.private, now.Add(-2*time.Hour), now.Add(-time.Hour))),
		"with another signer's certificate":   changed(signed(jobKey.Public(), jobKey, otherKeys.private, now.Add(-time.Hour), now.Add(time.Hour))),
		"without the authority's certificate": changed(func(c *tls.Config) { c.Certificates[0].Certificate = c.Certificates[0].Certificate[:1] }),
		"with a classical key exchange":       changed(func(c *tls.Config) { c.CurvePreferences = []tls.CurveID{tls.X25519, tls.CurveP256} }),
		"under TLS 1.2":                       changed(func(c *tls.Config) { c.MinVersion, c.MaxVersion = tls.VersionTLS12, tls.VersionTLS12 }),
		"that knows another server's key":     newJob(t, &jobsPortKeys{keys.private, otherKeys.peer}),
	} {
		// Under TLS 1.3 a client's handshake ends before the server checks its certificate.
		socket, err := tls.Dial("tcp", address, configuration)
		if err == nil {
			(&testClient{socket: socket}).send(helloFrame("one", "one password"))
			socket.SetReadDeadline(time.Now().Add(5 * time.Second))
			var answer [1]byte
			_, err = socket.Read(answer[:])
			socket.Close()
		}
		if err == nil || strings.Contains(err.Error(), "timeout") {
			t.Errorf("a client %s got the answer %v", name, err)
		}
	}
	for _, name := range []string{adminName, backupName} {
		if reply, err := connect(t, address, newJob(t, keys)).call(helloFrame(name, adminPassword)); err != nil || !bytes.Equal(reply, []byte{statusAuthenticationFailed}) {
			t.Errorf("the login of %s on the port for jobs answers %q, %v", name, reply, err)
		}
	}
}

func TestAJobHoldsOneConnection(t *testing.T) {
	serverKeys, keys, _ := newJobKeys(t)
	address := startJobsServer(t, serverKeys, func(serverLimits *limits) { serverLimits.maxJobs = 2 })
	job := newJob(t, keys)
	// Each login takes the place of the one before, so the job stays below the limit of two.
	var latest *testClient
	for range 5 {
		next := login(t, address, job, "one", "one password")
		if latest != nil {
			latest.requireEnd(t)
		}
		latest = next
	}
	login(t, address, newJob(t, keys), "one", "one password")
	latest.must(t, statusOK, putRequest("k", "v"))
}

func TestTheServerRefusesAJobPastItsMaximum(t *testing.T) {
	serverKeys, keys, _ := newJobKeys(t)
	address := startJobsServer(t, serverKeys, func(serverLimits *limits) { serverLimits.maxJobs = 2 })
	// Connections without a certificate take only a handshake's place.
	for range 50 {
		connect(t, address, nil)
	}
	first := login(t, address, newJob(t, keys), "one", "one password")
	second := login(t, address, newJob(t, keys), "one", "one password")
	waiting := newJob(t, keys)
	refused := connect(t, address, waiting)
	if reply, err := refused.call(helloFrame("one", "one password")); err != nil || !bytes.Equal(reply, append([]byte{statusInvalid}, "The server serves 2 jobs, the most that it admits at once."...)) {
		t.Fatalf("a third job of at most two is answered with %q, %v", reply, err)
	}
	refused.requireEnd(t)
	second.must(t, statusOK, putRequest("k", "v"))
	first.socket.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if reply, err := connect(t, address, waiting).call(helloFrame("one", "one password")); err == nil && bytes.Equal(reply, []byte{statusOK}) {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("after a job ended the waiting one is answered with %q, %v", reply, err)
		}
	}
}

// TestTheBinaryForwardsAJobsConnection runs the three programs that a deployment runs, and a second local connection
// that waits for the first.
func TestTheBinaryForwardsAJobsConnection(t *testing.T) {
	built, directory := buildBinary(t), t.TempDir()
	if printed, err := exec.Command(built, "make-job-keys", "-to", directory).CombinedOutput(); err != nil {
		t.Fatalf("make-job-keys failed: %v\n%s", err, printed)
	}
	if printed, err := exec.Command(built, "make-job-keys", "-to", directory).CombinedOutput(); err == nil {
		t.Fatalf("a second make-job-keys replaced the keys: %s", printed)
	}
	hash, err := hashPassword(adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	hashFile := filepath.Join(directory, "hash")
	if err := os.WriteFile(hashFile, []byte(hash), 0o600); err != nil {
		t.Fatal(err)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	jobsAddress := free.Addr().String()
	free.Close()
	_, address := runBinary(t, built, "-data-directory", filepath.Join(directory, "data"), "-admin-password-hash", hashFile,
		"-jobs-listen", jobsAddress, "-server-keys", filepath.Join(directory, "server-keys"))
	newProject(t, address, nil, "one")
	forwarder := exec.Command(built, "forward", "-server", jobsAddress, "-job-keys", filepath.Join(directory, jobKeysName), "-listen", "127.0.0.1:0")
	logged, err := forwarder.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := forwarder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		forwarder.Process.Kill()
		forwarder.Wait()
	})
	line := make([]byte, 256)
	read, err := logged.Read(line)
	_, after, found := strings.Cut(string(line[:read]), "forwards ")
	local, _, _ := strings.Cut(after, " to ")
	if err != nil || !found {
		t.Fatalf("the forwarder's first log line is %q, %v", line[:read], err)
	}
	first, err := client.Dialer{}.Dial(local, "one", "one password")
	if err != nil {
		t.Fatal(err)
	}
	// A value of 5 MiB crosses many TLS records in each direction.
	large := bytes.Repeat([]byte("0123456789abcdef"), 5<<16)
	if _, err := first.Put([]byte("k"), large); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		next, err := client.Dialer{}.Dial(local, "one", "one password")
		if err == nil {
			defer next.Close()
			var entry client.Entry
			if entry, _, err = next.Get([]byte("k")); err == nil && !bytes.Equal(entry.Value, large) {
				err = net.ErrClosed
			}
		}
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("a second local connection was served beside the first: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := first.Put([]byte("other"), nil); err != nil {
		t.Fatalf("the waiting connection ended the first: %v", err)
	}
	first.Close()
	select {
	case err := <-second:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the second local connection still waits after the first ended")
	}
}
