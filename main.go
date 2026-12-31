//go:build darwin || (linux && (arm64 || amd64))

// Command diskey serves a store's keys and values over TCP or a Unix socket. Its commands are "hash", which
// prints a password's hash, "backup", "verify", "make-job-keys", and "forward".
package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	pbkdf2passwords "github.com/varuniyer/PBKDF2-passwords"

	"github.com/varuniyer/Diskey/store"
)

// listenOn returns the listener of a flag's address, or of the inherited socket that fd/N names. With local it
// stops the program for an address that other machines reach, under a message that starts with messagePrefix.
func listenOn(flagName, listen string, local bool, messagePrefix string) net.Listener {
	refuse := func() {
		log.Fatalf("%s%s names a loopback address with a port, or fd/N of a Unix socket or a loopback socket, and it names %s.", messagePrefix, flagName, listen)
	}
	if number, inherited := strings.CutPrefix(listen, "fd/"); inherited {
		descriptor, err := strconv.ParseUint(number, 10, 31)
		if err != nil {
			log.Fatalf("%s fd/N takes a descriptor's number as N, and it names %s.", flagName, listen)
		}
		file := os.NewFile(uintptr(descriptor), listen)
		listener, err := net.FileListener(file)
		if err != nil {
			log.Fatal(err)
		}
		// The listener holds a duplicate of the descriptor.
		file.Close()
		switch address := listener.Addr().(type) {
		case *net.TCPAddr:
			if local && !address.AddrPort().Addr().Unmap().IsLoopback() {
				refuse()
			}
		case *net.UnixAddr:
			if address.Net != "unix" {
				log.Fatalf("%s fd/N takes a stream socket, and %s is a %s socket.", flagName, listen, address.Net)
			}
		default:
			log.Fatalf("%s fd/N takes a TCP or Unix stream socket, and %s is a %s socket.", flagName, listen, address.Network())
		}
		return listener
	}
	if local {
		address, err := netip.ParseAddrPort(listen)
		if err != nil || !address.Addr().IsLoopback() {
			refuse()
		}
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatal(err)
	}
	return listener
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "hash" {
		if err := pbkdf2passwords.HashCommand("diskey hash", pbkdf2passwords.NameFirst); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "backup" {
		backupCommand(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "verify" {
		verifyCommand(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "make-job-keys" {
		makeJobKeysCommand(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "forward" {
		forwardCommand(os.Args[2:])
		return
	}
	data := flag.String("data-directory", "", "The server keeps the store in this directory.")
	listen := flag.String("listen", "127.0.0.1:7001", "The server listens on this address, or with fd/N on the listening socket that its parent passed as descriptor N.")
	jobsListen := flag.String("jobs-listen", "", "The server admits jobs on this address, or with fd/N on an inherited socket, each under a certificate of the authority that -server-keys names.")
	serverKeysFile := flag.String("server-keys", "", "This file is the server-keys of make-job-keys.")
	metricsListen := flag.String("metrics-listen", "", "The server answers GET /metrics over HTTP on this loopback address, or with fd/N on an inherited socket. Setting the flag turns on the metrics page, which is off by default.")
	certificateFile := flag.String("certificate", "", "This file holds the TLS certificate chain in PEM.")
	keyFile := flag.String("key", "", "This file holds the certificate's private key in PEM.")
	adminHashFile := flag.String("admin-password-hash", "", "This file holds the line that \"diskey hash\" printed for the administrative password.")
	adminNetworkList := flag.String("admin-networks", "127.0.0.0/8,::1/128", "The administrative credential logs in from these networks, which commas separate.")
	backupHashFile := flag.String("backup-password-hash", "", "This file holds the line that \"diskey hash\" printed for the password of the backup credential, which network backups log in with.")
	backupNetworkList := flag.String("backup-networks", "127.0.0.0/8,::1/128", "The backup credential logs in from these networks, which commas separate.")
	compressMinimum := flag.Int("compress-minimum-bytes", 256, "The server compresses each value of at least this many bytes when it commits it.")
	compressionLevel := flag.Int("compression-level", 5, "The server compresses values with deflate at this level, from 1 to 9.")
	cacheBytes := flag.Int("cache-bytes", store.DefaultOptions.CacheBytes, "The server keeps at most about this many bytes of the tree's decoded nodes in memory.")
	checkpointBytes := flag.Int("checkpoint-bytes", store.DefaultOptions.CheckpointBytes, "A checkpoint is due once the changes in memory or the log's segment reach this many bytes, at least 1.")
	requestSemaphoreBytes := flag.Int("request-semaphore-bytes", semaphoreBytes, fmt.Sprintf("The request frames over %d bytes hold at most this many bytes together, at least %d.", largeBytes, maxRequestBytes))
	replySemaphoreBytes := flag.Int("reply-semaphore-bytes", semaphoreBytes, fmt.Sprintf("The scans, range scans, and multi-gets take %d bytes each of this many, at least %d.", maxReplyBytes, maxReplyBytes))
	flag.Parse()
	if *data == "" || *adminHashFile == "" || (*certificateFile == "") != (*keyFile == "") || (*jobsListen == "") != (*serverKeysFile == "") ||
		*cacheBytes < 0 || *requestSemaphoreBytes < maxRequestBytes || *replySemaphoreBytes < maxReplyBytes || *checkpointBytes < 1 {
		flag.Usage()
		os.Exit(2)
	}
	if os.Getenv("GOMAXPROCS") == "" && runtime.GOMAXPROCS(0) < minGOMAXPROCS {
		runtime.GOMAXPROCS(minGOMAXPROCS)
	}
	networksOf := func(list string) []netip.Prefix {
		var networks []netip.Prefix
		for _, listed := range strings.Split(list, ",") {
			network, err := netip.ParsePrefix(listed)
			if err != nil {
				log.Fatal(err)
			}
			networks = append(networks, network)
		}
		return networks
	}
	adminHash, err := os.ReadFile(*adminHashFile)
	if err != nil {
		log.Fatal(err)
	}
	admin, err := readPasswordHash(strings.TrimSpace(string(adminHash)))
	if err != nil {
		log.Fatal(err)
	}
	adminNetworks := networksOf(*adminNetworkList)
	var configuration *tls.Config
	if *certificateFile != "" {
		certificate, err := tls.LoadX509KeyPair(*certificateFile, *keyFile)
		if err != nil {
			log.Fatal(err)
		}
		// A renewal replaces one file and then the other, so the files can hold a pair that fails to load.
		// Each handshake loads them, and the last pair that loaded serves until they load again.
		var served atomic.Pointer[tls.Certificate]
		served.Store(&certificate)
		configuration = &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			if renewed, err := tls.LoadX509KeyPair(*certificateFile, *keyFile); err != nil {
				log.Print("The certificate and key failed to load, so the last pair that loaded serves: ", err)
			} else {
				served.Store(&renewed)
			}
			return served.Load(), nil
		}}
	}
	// Without a certificate the server speaks plain text, which only a Unix socket or a loopback address may carry.
	listener := listenOn("-listen", *listen, configuration == nil, "Without -certificate and -key, ")
	var metricsListener net.Listener
	if *metricsListen != "" {
		// The metrics go out as plain text to every process that reaches the socket.
		metricsListener = listenOn("-metrics-listen", *metricsListen, true, "")
	}
	if configuration != nil {
		listener = tls.NewListener(listener, configuration)
	}
	var jobsListener net.Listener
	var jobsConfiguration *tls.Config
	if *jobsListen != "" {
		keys, err := readJobKeys(*serverKeysFile, serverKeysName)
		if err != nil {
			log.Fatal(err)
		}
		if jobsConfiguration, err = keys.serverConfiguration(); err != nil {
			log.Fatal(err)
		}
		jobsListener = listenOn("-jobs-listen", *jobsListen, false, "")
	}
	opened, err := store.Open(*data, store.Options{CacheBytes: *cacheBytes, CheckpointBytes: *checkpointBytes})
	if err != nil {
		log.Fatal(err)
	}
	if err := opened.SetCompression(*compressMinimum, *compressionLevel); err != nil {
		log.Fatal(err)
	}
	server, err := newServer(opened, admin, adminNetworks)
	if err != nil {
		log.Fatal(err)
	}
	server.requestSemaphore, server.replySemaphore = newByteSemaphore(*requestSemaphoreBytes), newByteSemaphore(*replySemaphoreBytes)
	if *backupHashFile != "" {
		backupHash, err := os.ReadFile(*backupHashFile)
		if err != nil {
			log.Fatal(err)
		}
		backup, err := readPasswordHash(strings.TrimSpace(string(backupHash)))
		if err != nil {
			log.Fatal(err)
		}
		if err := server.admitBackup(backup, networksOf(*backupNetworkList)); err != nil {
			log.Fatal(err)
		}
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-stop
		// Close waits for a commit in progress, and every later commit fails.
		if err := opened.Close(); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	log.Printf("diskey serves %s on %s.", *data, listener.Addr())
	if metricsListener != nil {
		log.Printf("diskey serves metrics on %s.", metricsListener.Addr())
		go func() { log.Fatal(server.serveMetrics(metricsListener)) }()
	}
	if jobsListener != nil {
		log.Printf("diskey serves jobs on %s.", jobsListener.Addr())
		go func() { log.Fatal(server.serveJobs(jobsListener, jobsConfiguration)) }()
	}
	log.Fatal(server.serve(listener))
}
