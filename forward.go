package main

import (
	"crypto/mldsa"
	"crypto/tls"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"os"
	"time"
)

// forward carries one local connection to the server's port for jobs and back until either end closes.
func forward(local net.Conn, address string, keys *jobsPortKeys, job *mldsa.PrivateKey) error {
	defer local.Close()
	configuration, err := keys.clientConfiguration(job)
	if err != nil {
		return err
	}
	connection, err := tls.DialWithDialer(&net.Dialer{Timeout: authenticationDeadline}, "tcp", address, configuration)
	if err != nil {
		return err
	}
	defer connection.Close()
	ended := make(chan error, 2)
	carry := func(to, from net.Conn) {
		_, err := io.Copy(to, from)
		ended <- err
	}
	go carry(connection, local)
	go carry(local, connection)
	first := <-ended
	local.Close()
	connection.Close()
	<-ended
	return first
}

func forwardCommand(arguments []string) {
	flags := flag.NewFlagSet("forward", flag.ExitOnError)
	server := flags.String("server", "", "The command connects to the -jobs-listen port of the server at this host and port.")
	jobKeysFile := flags.String("job-keys", "", "This file is the job-keys of make-job-keys.")
	listen := flags.String("listen", "127.0.0.1:7001", "The command takes the job's connection on this loopback address, or with fd/N on an inherited socket.")
	flags.Parse(arguments)
	if *server == "" || *jobKeysFile == "" || flags.NArg() > 0 {
		flags.Usage()
		os.Exit(2)
	}
	keys, err := readJobKeys(*jobKeysFile, jobKeysName)
	if err != nil {
		log.Fatal(err)
	}
	job, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		log.Fatal(err)
	}
	// The job's side is plain text.
	listener := listenOn("-listen", *listen, true, "")
	log.Printf("diskey forwards %s to %s.", listener.Addr(), *server)
	// The server admits one connection for a key, so a second local connection waits until the first ends.
	for {
		local, err := listener.Accept()
		if err != nil {
			log.Fatal(err)
		}
		if err := forward(local, *server, keys, job); err != nil && !errors.Is(err, net.ErrClosed) {
			log.Printf("The connection to %s ended: %v", *server, err)
			// A client that connects again at once meets the same error, so it waits.
			time.Sleep(time.Second)
		}
	}
}
