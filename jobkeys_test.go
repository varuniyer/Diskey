package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newJobKeys(t *testing.T) (server, jobs *jobsPortKeys, directory string) {
	t.Helper()
	directory = t.TempDir()
	if err := writeJobKeys(directory); err != nil {
		t.Fatal(err)
	}
	server, err := readJobKeys(filepath.Join(directory, serverKeysName), serverKeysName)
	if err != nil {
		t.Fatal(err)
	}
	if jobs, err = readJobKeys(filepath.Join(directory, jobKeysName), jobKeysName); err != nil {
		t.Fatal(err)
	}
	return server, jobs, directory
}

func TestAKeyFileAtTheWrongEndIsRefused(t *testing.T) {
	serverKeys, _, directory := newJobKeys(t)
	line := strings.TrimSpace(serverKeys.line(serverKeysName))
	if _, err := readJobKeys(filepath.Join(directory, jobKeysName), serverKeysName); err == nil {
		t.Error("the server reads job-keys")
	}
	for _, content := range []string{"", serverKeysName + " AAAA " + strings.Repeat("A", 43) + "=", line[:len(line)-4], line + " more"} {
		file := filepath.Join(directory, "changed")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := readJobKeys(file, serverKeysName); err == nil || strings.Contains(err.Error(), "AAAA") {
			t.Errorf("the server's reader answers %v for a changed line", err)
		}
	}
}
