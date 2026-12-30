package main

import (
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// Each names a file of make-job-keys and starts that file's one line.
const serverKeysName, jobKeysName = "server-keys", "job-keys"

// In jobsPortKeys, peer is the SHA-256 of the other end's public key. In job-keys, private is the authority's key,
// which signs the certificate over the key that each job makes for itself.
type jobsPortKeys struct {
	private *mldsa.PrivateKey
	peer    [sha256.Size]byte
}

func (keys *jobsPortKeys) line(word string) string {
	return word + " " + base64.StdEncoding.EncodeToString(keys.private.Bytes()) + " " + base64.StdEncoding.EncodeToString(keys.peer[:]) + "\n"
}

// The error of readJobKeys leaves the line out, because it holds a secret.
func readJobKeys(name, word string) (*jobsPortKeys, error) {
	content, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(content))
	if len(fields) != 3 || fields[0] != word {
		return nil, fmt.Errorf("%s must hold the one line of make-job-keys that starts with %s", name, word)
	}
	seed, seedErr := base64.StdEncoding.DecodeString(fields[1])
	peer, peerErr := base64.StdEncoding.DecodeString(fields[2])
	if seedErr != nil || peerErr != nil || len(seed) != mldsa.PrivateKeySize || len(peer) != sha256.Size {
		return nil, fmt.Errorf("%s must hold two fields of 32 bytes in base64 after %s", name, word)
	}
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed)
	if err != nil {
		return nil, err
	}
	return &jobsPortKeys{private, [sha256.Size]byte(peer)}, nil
}

func hashOf(key *mldsa.PublicKey) [sha256.Size]byte { return sha256.Sum256(key.Bytes()) }

// An existing file stops writeJobKeys, because jobs may hold the other half of its keys.
func writeJobKeys(directory string) error {
	server, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return err
	}
	authority, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		return err
	}
	for name, line := range map[string]string{
		serverKeysName: (&jobsPortKeys{server, hashOf(authority.PublicKey())}).line(serverKeysName),
		jobKeysName:    (&jobsPortKeys{authority, hashOf(server.PublicKey())}).line(jobKeysName),
	} {
		file, err := os.OpenFile(filepath.Join(directory, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = file.WriteString(line)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}

func makeJobKeysCommand(arguments []string) {
	flags := flag.NewFlagSet("make-job-keys", flag.ExitOnError)
	to := flags.String("to", "", "The command writes server-keys and job-keys into this existing directory.")
	flags.Parse(arguments)
	if *to == "" || flags.NArg() > 0 {
		flags.Usage()
		os.Exit(2)
	}
	if err := writeJobKeys(*to); err != nil {
		log.Fatal(err)
	}
}
