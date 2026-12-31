package main

import (
	"errors"

	pbkdf2passwords "github.com/varuniyer/PBKDF2-passwords"
)

// hashIterations is a variable so that a test can lower it.
var hashIterations = pbkdf2passwords.Iterations

// derivations bounds the key derivations that run at once, each of which takes a processor for
// hashIterations rounds.
var derivations = make(pbkdf2passwords.Limit, 4)

func hashPassword(password string) (string, error) {
	return pbkdf2passwords.NameFirst.Hash(password, hashIterations, derivations)
}

func readPasswordHash(hash string) (*pbkdf2passwords.Check, error) {
	check, err := pbkdf2passwords.NameFirst.Read(hash, derivations)
	if err == pbkdf2passwords.ErrForm {
		err = errors.New("A password hash is a line that \"diskey hash\" printed.")
	}
	return check, err
}
