package main

import "encoding/hex"

const postgresqlRole, postgresqlDatabase = "bench", "test"

// postgresqlPassword is the password of postgresqlRole. It is the project's password in hex, because go-ycsb
// puts it into a URL unescaped.
func postgresqlPassword(projectPassword string) string {
	return hex.EncodeToString([]byte(projectPassword))
}
