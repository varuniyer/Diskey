package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/varuniyer/Diskey/store"
)

func backupCommand(arguments []string) {
	flags := flag.NewFlagSet("backup", flag.ExitOnError)
	data := flags.String("data-directory", "", "The server keeps the store in this directory.")
	to := flags.String("to", "", "The backup goes into this existing empty directory.")
	from := flags.String("from", "", "The backup comes over the network from the server at this host and port, in place of -data-directory.")
	passwordFile := flags.String("password-file", "", "With -from, this file holds the backup credential's password in its first line, and its mode grants access to its owner alone.")
	certificateAuthorityFile := flags.String("certificate-authority-file", "", "With -from, this file holds the certificates in PEM that the command trusts for the server, in place of the system's.")
	flags.Parse(arguments)
	if (*from != "") == (*data != "") || *to == "" || (*from != "") != (*passwordFile != "") || *from == "" && *certificateAuthorityFile != "" || flags.NArg() > 0 {
		flags.Usage()
		os.Exit(2)
	}
	var summary store.Summary
	var err error
	if *from != "" {
		var password string
		if password, err = readPasswordFile(*passwordFile); err != nil {
			log.Fatal(err)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		summary, err = backupFrom(ctx, *from, password, *certificateAuthorityFile, *to)
	} else {
		summary, err = store.Backup(*data, *to)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(summary)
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
