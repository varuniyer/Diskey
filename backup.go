package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/varuniyer/diskey/store"
)

func backupCommand(arguments []string) {
	flags := flag.NewFlagSet("backup", flag.ExitOnError)
	data := flags.String("data-directory", "", "The server keeps the store in this directory.")
	to := flags.String("to", "", "The backup goes into this existing empty directory.")
	replicaOf := flags.String("replica-of", "", "The backup comes over the network from the server at this host and port, in place of -data-directory, and -to stays a backup.")
	replicaPasswordFile := flags.String("replica-password-file", "", "With -replica-of, this file holds the replication credential's password in its first line, and its mode grants access to its owner alone.")
	replicaCertificateAuthorityFile := flags.String("replica-certificate-authority-file", "", "With -replica-of, this file holds the certificates in PEM that the command trusts for the server, in place of the system's.")
	flags.Parse(arguments)
	if (*replicaOf != "") == (*data != "") || *to == "" || (*replicaOf != "") != (*replicaPasswordFile != "") || *replicaOf == "" && *replicaCertificateAuthorityFile != "" || flags.NArg() > 0 {
		flags.Usage()
		os.Exit(2)
	}
	var summary store.Summary
	var err error
	if *replicaOf != "" {
		var password string
		if password, err = readPasswordFile(*replicaPasswordFile); err != nil {
			log.Fatal(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		summary, err = backupFrom(ctx, *replicaOf, password, *replicaCertificateAuthorityFile, *to)
	} else {
		summary, err = store.Backup(*data, *to)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(summary)
}

// backupFrom backs up the store of the server at address into the empty directory to. It first copies the store
// into a new directory beside to, as a replica does, and then backs that copy up, so an interrupted backup
// leaves to without data.btree.
func backupFrom(ctx context.Context, address, password, replicaCertificateAuthorityFile, to string) (summary store.Summary, err error) {
	copied, err := os.MkdirTemp(filepath.Dir(filepath.Clean(to)), filepath.Base(to)+".partial-*")
	if err != nil {
		return summary, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(copied)) }()
	opened, err := store.Open(copied)
	if err != nil {
		return summary, err
	}
	replica, err := newReplica(nil, opened, address, replicationName, password, replicaCertificateAuthorityFile)
	if err == nil {
		replica.stopWhenCaughtUp = true
		err = replica.connect(ctx)
	}
	// connect returns nil for an ended context too, with a copy that may lack commits.
	if err == nil {
		err = ctx.Err()
	}
	if err = errors.Join(err, opened.Close()); err != nil {
		return summary, err
	}
	return store.Backup(copied, to)
}

func verifyCommand(arguments []string) {
	if len(arguments) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: diskey verify DIRECTORY")
		os.Exit(2)
	}
	summary, err := store.Verify(arguments[0])
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(summary)
}
