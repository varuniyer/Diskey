package main

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// The tests hash many passwords, and a hash carries its own count for the checks.
	hashIterations = 20000
	os.Exit(m.Run())
}

func TestHashPasswordPrintsAHashThatItsCheckAccepts(t *testing.T) {
	hash, err := hashPassword("a password")
	if err != nil || !strings.HasPrefix(hash, "pbkdf2-sha256$20000$") {
		t.Fatalf("the hash of a password is %q, %v", hash, err)
	}
	check, err := readPasswordHash(hash)
	if err != nil || !check.AcceptsCached("a password") || check.AcceptsCached("another password") {
		t.Fatalf("the hash %q reads with %v and accepts another password than its own", hash, err)
	}
	if _, err := readPasswordHash("a password"); err == nil || !strings.Contains(err.Error(), `"diskey hash"`) {
		t.Errorf("a line that is no hash reads with %v", err)
	}
	// While the test holds the whole capacity of the bound, a derivation waits.
	for range cap(derivations) {
		derivations <- struct{}{}
	}
	accepted := make(chan bool, 1)
	go func() { accepted <- check.AcceptsCached("another password") }()
	select {
	case <-accepted:
		t.Error("a derivation ran beside as many as the bound admits")
	case <-time.After(50 * time.Millisecond):
	}
	for range cap(derivations) {
		<-derivations
	}
	if <-accepted {
		t.Error("the check accepts another password than its own")
	}
}
