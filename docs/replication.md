# Replication

## What a Replica Is

A replica is a server that holds a copy of another server's store, which is the primary. It serves reads from its copy and answers each write and administrative request with the status Replica (see [Protocol](protocol.md)). The copy may lag the primary by the commits that the replica has yet to receive, so a read on a replica can return a state that the primary left earlier.

A replica appends the primary's records to its own segments byte for byte, and it verifies every record's length and chained checksum before it writes (see [File Formats and Recovery](format.md)). It receives a commit only after the primary acknowledged it, so each state that a replica serves is a state that the primary held after a commit.

The replica logs how far it lags the primary once a minute. It reconnects after a lost connection, after 1 second at first and then after at most 30 seconds, and it stops with an error when its log diverged from the primary's or the primary's segment is older than its own.

## Command Lines

The primary admits replicas through the replication credential, whose hash `diskey hash` prints (see [Credentials](credentials.md)):

```
diskey -data-directory /var/lib/diskey -admin-password-hash admin-password-hash -replication-password-hash replication-password-hash -replication-networks 192.0.2.0/24 -certificate certificate.pem -key key.pem -listen 192.0.2.1:7001
```

The replica runs on an empty directory that exists before it starts, and it reads the replication password from a file whose mode is 0600 or tighter, so the password stays out of the command line and the environment (see [Server](server.md) for the flags):

```
diskey -data-directory /var/lib/diskey-replica -admin-password-hash admin-password-hash -replica-of 192.0.2.1:7001 -replica-password-file replication-password -replica-certificate-authority-file certificate.pem -listen 192.0.2.2:7001
```

With `-replica-synchronous` the replica sends operation 21 in place of operation 20, and it writes the state that the primary reports to `synchronous-state`.

The replica connects over TLS and checks the primary's certificate against the host in `-replica-of`. A loopback address takes plain TCP unless `-replica-certificate-authority-file` is set. The project credentials of the replica are the primary's, which the replica loads from the stream.

## What the Stream Exposes

The stream holds the last checkpoint and the log after it, so a holder of the replication password reads every project's keys, values, and password hashes. The TLS connection keeps the stream from other readers of the network.

## The Role File

A replica's first start writes the file `role` into its data directory, and the file holds the text `follower`. A server started without `-replica-of` refuses a directory that holds the file, and a server started with `-replica-of` refuses a directory that holds files and no role file. A primary's directory therefore stays a primary's.

## The Replica's Identity and State

A replica that counts for the primary's writes (see [Protocol](protocol.md), operation 21) holds two more files in its data directory. `follower-identity` holds 32 hexadecimal digits and a line end, the 16 random bytes that the replica's first start made, and the primary counts replicas by that identity. `synchronous-state` holds four decimal numbers on one line: the state that the primary last reported, the number of replicas that its writes wait for, the number of replicas that it counts, and the sequence number of the replica's log at that reply. The replica replaces each file by writing a temporary file, syncing it, renaming it, and syncing the directory. Both files sit outside the log, so the log format stays as [File Formats and Recovery](format.md) states it, and the store ignores them.

## Segments and Checkpoints

A replica appends the primary's records to segments with the primary's numbers. When the primary starts a segment, the replica starts it too and writes a checkpoint of its own from the changes before it, so the replica's checkpoints follow the primary's `-checkpoint-bytes`. The replica trims its own log by its own `-log-retain-bytes`.

The primary keeps every segment that a connected replica has still to read. A replica that was away can ask for a segment that the primary has trimmed. It then copies the primary's last checkpoint into a temporary file, writes the value files out of it, syncs them, truncates the temporary file to the tree, syncs it, renames it over its tree, removes its older segments, and reads the log from the checkpoint's segment on. Reads continue on the old state until the swap. A crash during the copy leaves the old state.
