# Backup

## What a Backup Is

A backup is a directory that holds the tree of the source's last checkpoint, the value files that it names, and the log after it, through the last marker of each segment. `Backup` takes a shared `flock` on `data.btree` while it reads. The server's checkpoints then append to the tree and keep its free pages, the value files that they drop, and the whole log, so a backup reads a consistent state while a server has the store open. It opens the files read-only and leaves the directory lock to the server (see [File Formats and Recovery](format.md)).

A backup holds every commit that the store acknowledged before `Backup` read the size of the last segment (see [Commits](format.md#commits)) and can hold one more, a commit whose marker the page cache holds and that the store is still waiting to acknowledge. A power cut at that moment could leave the same state (see [Durability](durability.md)). A commit that the server answered with an error and logged as `A commit failed` is part of a backup when its marker reached the page cache.

## Go Functions

`store.Backup(data, to)` takes the directory `data` of a store and an existing empty directory `to`, and returns a `Summary`. It writes the tree to `data.btree.tmp` and each value file and segment under its own name, all with mode 0600, syncs them, verifies the result, syncs `to`, renames the tree to `data.btree`, and syncs `to` again. An interrupted backup leaves its directory without `data.btree`, so the directory fails to verify. A failure removes what the backup wrote.

`store.Verify(directory)` returns a `Summary` for a directory's store. It checks every page that the checkpoint reaches, the order of the keys, the number of keys that each inner node states, that each page is in use or free, the size of each value file, each large value's record, each file's count of dead bytes, and every record of the log after the checkpoint. It returns an error for damage and for a segment that ends anywhere but at a marker.

## Commands

```
diskey backup -data-directory /var/lib/diskey -to /srv/backups/2026-12-21
diskey verify /srv/backups/2026-12-21
```

`backup` takes the store's directory in `-data-directory` and an existing empty directory in `-to`. It runs beside a server that has the store open and beside a stopped server, and it reads the file system alone, so it needs the user that owns the store's files (their mode is 0600) or root. On success it prints one line to standard output, and `verify` prints the same line for a backup directory, so an operator compares the two after a transfer:

```
sequence <number>, <number> keys, <number> bytes, sha256 <64 hex digits>
```

The bytes and the SHA-256 cover the tree followed by the value files, in the order of their names, and the segments. The command syncs the backup's files and `-to`, so the operator syncs the parent of a `-to` directory that the operator just made. A failure logs one line to standard error and exits with status 1. A wrong command line prints its usage and exits with status 2.

## Network Backup

```
diskey backup -replica-of diskey.example.net:7001 -replica-password-file replication-password -to /srv/backups/2026-12-28
```

`backup -replica-of` backs up a running server from another machine, and the directory of `-to` stays a backup. It logs in with the replication credential, whose password `-replica-password-file` holds, so the server needs `-replication-password-hash` and must admit the command's address in `-replication-networks` (see [Server](server.md)). The command connects as a replica does, with `-replica-certificate-authority-file` for the certificates that it trusts (see [What a Replica Is](replication.md#what-a-replica-is)).

Such a backup holds the commits that [What a Backup Is](#what-a-backup-is) states, counted from the command's first request for the log. The command first copies the store into a new directory beside `-to`, as a replica does (see [Replication](replication.md)), then backs that copy up into `-to` and removes the copy, so the disk of `-to` needs room for two copies. It reads the whole store on each run. An interrupted backup fails to verify (see [Go Functions](#go-functions)), and a killed command can also leave the copy, whose name starts with the name of `-to` and `.partial-`.

## Restore

A restore is a copy of the backup's files, with their names unchanged, into an empty directory that becomes a server's `-data-directory` directory. The server verifies each page and record that it reads (see [File Formats and Recovery](format.md)). A server that opens the backup directory itself changes the backup, so the restore copies first. The project credentials return with the data. The administrative password hash file and the TLS files lie outside the store, so each needs a backup of its own.

## What a Backup Contains

- The backup holds each project's keys, values, and versions.
- The backup holds each project's credential, a password hash that allows offline guesses of the password (see [Credentials](credentials.md)).
- The backup copies the tree's free pages, the value files with their dead records, and the log after the checkpoint, so it can hold superseded and deleted values. It is as large as the source's tree, value files, and that log. A deletion reaches a backup when the operator discards that backup.

A backup is plaintext and keeps the mode 0600. It needs the protection of the data directory, such as an encrypted file system, or a tool like `age` run on its files.
