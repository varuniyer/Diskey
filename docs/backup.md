# Backup

## What a Backup Is

A backup is a directory that holds the tree of the source's last checkpoint, the value files that it names, and the log after it, through the last marker of each segment. A backup takes a shared `flock` on `data.btree` while it reads. The server's checkpoints then append to the tree and keep its free pages, the value files that they drop, and the whole log, so a backup reads a consistent state while a server has the store open. It opens the files read-only and leaves the directory lock to the server (see [File Formats and Recovery](format.md)).

A backup holds every commit that the store acknowledged before the backup read where the log's segments end, which it does before it copies a file, (see [Commits](format.md#commits)) and can hold one more, a commit whose marker the page cache holds and that the store is still waiting to acknowledge. A power cut at that moment could leave the same state (see [Durability](durability.md)). A commit that the server answered with an error and logged as `A commit failed` is part of a backup when its marker reached the page cache.

## Go Functions

`store.Backup(data, to)` takes the directory `data` of a store and an existing empty directory `to`, and returns a `Summary`. It writes the tree to `data.btree.tmp` and each value file and segment under its own name, all with mode 0600, syncs them, verifies the result, syncs `to`, renames the tree to `data.btree`, and syncs `to` again. An interrupted backup leaves its directory without `data.btree`, so the directory fails to verify. A failure removes what the backup wrote.

`Store.OpenBackup` returns those files of an open store as a `BackupSnapshot`, which reads them from any offset, and `NewBackup` returns the `BackupWriter` that takes them. `Backup` joins the two, and a network backup puts the connection between them (see [Network Backup](#network-backup)).

`store.Verify(directory)` returns a `Summary` for a directory's store. It checks every page that the checkpoint reaches, the order of the keys, the number of keys that each inner node states, that each page is in use or free, the size of each value file, each large value's record, each file's count of dead bytes, that the tree of expiries holds exactly the keys' expiries, and every record of the log after the checkpoint. It returns an error for damage and for a segment that ends anywhere but at a marker.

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

A network backup backs up a running server from another machine. The server admits it through the backup credential, whose hash `diskey hash` prints (see [Credentials](credentials.md) and [Server](server.md)):

```
diskey -data-directory /var/lib/diskey -admin-password-hash admin-password-hash -backup-password-hash backup-password-hash -backup-networks 192.0.2.0/24 -certificate certificate.pem -key key.pem -listen 192.0.2.1:7001
diskey backup -from 192.0.2.1:7001 -password-file backup-password -certificate-authority-file certificate.pem -to /srv/backups/2026-12-28
```

`backup -from` logs in with the password that the file of `-password-file` holds. The file's mode is 0600 or tighter, so the password stays out of the command line and the environment. The command's address must lie in the server's `-backup-networks`. It connects over TLS and checks the server's certificate against the host in `-from`, trusting the certificates in `-certificate-authority-file` when it is set. A loopback address takes plain TCP unless that file is set.

The server reads the backup's files from its store while it commits and checkpoints, and sends them through operation 20 (see [Protocol](protocol.md)). The command writes them straight into the directory of `-to`, so that disk needs room for one backup. It reads the whole store on each run. `backup -from` then verifies the directory and gives the tree its name, as `store.Backup` does (see [Go Functions](#go-functions)), so the backup holds what [What a Backup Is](#what-a-backup-is) states.

A backup fails on a refusal or a failed read on the server, damaged bytes that the verification finds, and an interrupt or a SIGTERM before the last reply arrived. [Go Functions](#go-functions) states what a failed or a killed backup leaves.

When a connection breaks after the server has named the backup's files, `backup -from` connects again and asks for the rest, from the byte where it stopped. It tries again each second while the server is away, until the server answers, a signal stops it, or the server refuses, as it does after a checkpoint (see [Protocol](protocol.md)). A command that was killed starts over.

The server holds its shared `flock` while it sends a backup, so its directory grows meanwhile, and releases it when the connection ends. [Limits](limits.md) states how many backups it sends at once and when it ends a stalled one.

The replies hold the last checkpoint and the log after it, so a holder of the backup password reads [what a backup contains](#what-a-backup-contains). The TLS connection keeps them from other readers of the network.

## Restore

A restore is a copy of the backup's files, with their names unchanged, into an empty directory that becomes a server's `-data-directory` directory. The server verifies each page and record that it reads (see [File Formats and Recovery](format.md)). A server that opens the backup directory itself changes the backup, so the restore copies first. The project credentials return with the data. The administrative password hash file and the TLS files lie outside the store, so each needs a backup of its own.

## What a Backup Contains

- The backup holds each project's keys, values, and versions.
- The backup holds each project's credential, a password hash that allows offline guesses of the password (see [Credentials](credentials.md)).
- The backup copies the tree's free pages, the value files with their dead records, and the log after the checkpoint, so it can hold superseded and deleted values. It is as large as the source's tree, value files, and that log. A deletion reaches a backup when the operator discards that backup.

A backup is plaintext and keeps the mode 0600. It needs the protection of the data directory, such as an encrypted file system, or a tool like `age` run on its files.
