# Server

`diskey` serves one store's directory, which exists before the server starts:

```
diskey -data-directory /var/lib/diskey -admin-password-hash admin-password-hash -certificate certificate.pem -key key.pem -listen 192.0.2.1:7001
```

| Flag | Meaning |
| --- | --- |
| `-data-directory` | The directory of the store (see [File Formats and Recovery](format.md)). |
| `-admin-password-hash` | The file that holds the administrative password's hash (see [Credentials](credentials.md)). |
| `-admin-networks` | The networks from which the administrative credential logs in, as prefixes with commas between them. The default is `127.0.0.0/8,::1/128`. |
| `-listen` | The address that the server listens on, or `fd/N` for an inherited socket (see [Inherited Sockets](#inherited-sockets)). The default is `127.0.0.1:7001`. |
| `-metrics-listen` | The loopback address, or `fd/N`, on which the server answers `GET /metrics` (see [Metrics](#metrics)). Setting the flag turns on the metrics page. |
| `-jobs-listen` and `-server-keys` | The address, or `fd/N`, on which the server admits jobs, and the `server-keys` of `diskey make-job-keys` (see [Jobs](#jobs)). |
| `-certificate` and `-key` | The files that hold the TLS certificate chain and its private key in PEM. |
| `-compress-minimum-bytes` and `-compression-level` | The server compresses each value of at least that many bytes, 256 by default, with deflate at that level, from 1 to 9 and 5 by default (see [Compression](#compression)). |
| `-cache-bytes` | About the most memory in bytes for decoded nodes of the tree, 512 MiB by default (see [Limits](limits.md)). |
| `-request-semaphore-bytes` and `-reply-semaphore-bytes` | The server bounds large requests and scan and multi-get replies with these semaphores, which hold 128 MiB each by default and at least 64 MiB and 8 MiB (see [Limits](limits.md#server)). |
| `-checkpoint-bytes` | The bytes of changes in memory, or of the log's segment, at which a checkpoint is due, 128 MiB by default and at least 1 (see [Checkpoints](format.md#checkpoints)). |
| `-backup-password-hash` and `-backup-networks` | The file that holds the backup credential's password hash, and the networks from which it logs in, as prefixes with commas between them. The default is `127.0.0.0/8,::1/128`. A server admits network backups only when it has the hash (see [Network Backup](backup.md#network-backup)). |

With `-certificate` and `-key`, every connection is TLS under Go's default settings for a server, which accept TLS 1.2 and TLS 1.3. The server loads the two files at its start and stops when they fail to load. It loads them again at each handshake, so a renewed pair serves the next connection without a restart. While the files hold a pair that fails to load, as between the two renames of a renewal, the server logs the error and serves the last pair that loaded.

Without the two flags the server speaks the protocol over plain TCP, and it starts only when `-listen` names a loopback IP address, such as `127.0.0.1:7001` or `[::1]:7001`, or an inherited Unix socket or loopback socket.

The server sets `GOMAXPROCS` to at least 4, unless the environment sets it.

## Inherited Sockets

With `-listen fd/N` the server accepts connections on descriptor N, a listening TCP or Unix stream socket that its parent process passes to it. An init that creates a Unix socket and passes it as descriptor 3 starts the server with `-listen fd/3`. The server ends TLS on that socket under `-certificate` and `-key` as it does on an address. The parent owns the socket's path and permissions, and the server leaves the path in place when it exits.

A peer of a Unix socket runs on the server's machine and has no IP address, so `-admin-networks` and `-backup-networks` admit it when they hold `127.0.0.1` or `::1`, as their defaults do. Behind a proxy on the machine that connects to the socket, every client of the proxy therefore logs in from a loopback address, and the proxy's access rules decide which clients reach the administrative and backup credentials.

The server writes its log to standard error. Its first line names the address that it listens on, which shows the port when `-listen` asks for port 0. On SIGTERM or SIGINT the server finishes the commit and the checkpoint in progress, closes the store, and exits.

## Expiry

Each commit first deletes the keys whose expiry has passed, and then applies the clients' writes. Without a write, a timer starts such a commit at the next expiry, at least 100 milliseconds after the commit before it. One commit deletes at most 4,096 expired keys. While more remain, the next commit follows at once and takes the writes that arrived meanwhile. A read returns an expired key until the commit that deletes it, so a key can outlive its time to live by the 100 milliseconds and the time of a commit, and by more behind such a backlog.

The server reads the system's clock at its start and then follows the monotonic clock. Expiries therefore keep their timing through a step of the system's clock until the next start. A wrong clock at the start shifts the expiries of the keys that the store already holds. Set the system's clock before the server starts.

After a failed commit, or a failure to find or delete expired keys, the server logs the error and leaves expired keys in place for a minute. The commits of that minute still hold the clients' writes.

## Jobs

With `-jobs-listen` the server opens a port for jobs beside the one of `-listen`, for programs that hold one key which I made in advance, such as batch jobs that start on machines I never registered. `-listen` keeps its own clients and rules.

```
diskey make-job-keys -to keys
diskey -data-directory /var/lib/diskey -admin-password-hash admin-password-hash -jobs-listen 192.0.2.1:7002 -server-keys keys/server-keys
diskey forward -server 192.0.2.1:7002 -job-keys job-keys -listen 127.0.0.1:7001
```

`diskey make-job-keys` writes two files of one line each. `server-keys` stays with the server, and `job-keys` goes to every job as its secret. Each line starts with its file's name and then holds the 32-byte seed of an ML-DSA-65 key and the SHA-256 of the other end's public key, both in base64. The key of `job-keys` signs the jobs' certificates.

`diskey forward` runs beside the job. It makes a key pair in memory at its start, and signs itself a certificate for each connection, which is valid for an hour from then. The server checks a certificate only when a connection starts, so a connection may last longer. The job's client connects to the forwarder's loopback address over plain TCP and logs in with its project's password.

A job holds one connection. The forwarder serves one local connection at a time, and a second one waits until the first ends. When a key that has a connection opens another, the server closes the earlier one, so a job that lost its network connects again at once. [Limits](limits.md#server) states how many jobs the server admits.

The port takes TLS 1.3 alone, with the key exchange X25519MLKEM768. Both ends' certificates hold ML-DSA-65 keys and signatures, and each end knows the other's key by its SHA-256, whatever name or address the other has. The server refuses a job's certificate over another type of key than ML-DSA, and it refuses the names `admin` and `backup` on this port from every address.

The server counts connections by key pair, and a holder of `job-keys` makes its own key pairs, so keep `job-keys` as a password is kept. To shut out a leaked file, make new keys and restart the server with them, which ends the access of every holder of the old file. The projects' passwords remain a second check.

## Metrics

With `-metrics-listen` the server answers `GET /metrics` over plain HTTP in Prometheus's text format. The address is a loopback address or an inherited Unix or loopback socket, and the page answers every process that reaches the socket.

| Metric | Value |
| --- | --- |
| `diskey_requests_total{operation}` | This counts request frames by operation (see [Protocol](protocol.md)). |
| `diskey_replies_total{status}` | This counts replies by status, those to first frames included. |
| `diskey_expired_keys_total` | This counts the keys that the server deleted at their expiry (see [Expiry](#expiry)). |
| `diskey_commits_total` and `diskey_commit_failures_total` | These count the commits that succeeded and those that failed. Each commit holds a group of writes, the deletes of expired keys, or both. |
| `diskey_sequence` | This is the sequence number of the last commit. |
| `diskey_connections` and `diskey_snapshots` | These count the open client connections and the snapshots that they hold. |
| `go_memstats_heap_alloc_bytes` and `go_goroutines` | These report the bytes of allocated heap objects and the number of goroutines. |

## Compression

The server compresses each value of at least `-compress-minimum-bytes` bytes with deflate when it commits the value. A read, a scan, and a value condition see the value as the client wrote it. The log holds a compressed value as a compressed put (see [File Formats and Recovery](format.md)), and the tree holds it compressed too, so a backup and a checkpoint copy the compressed bytes.

The compression suits values of text and structured data, such as JSON. The administrative credential can set a dictionary of up to 32 KiB with operation 22 (see [Protocol](protocol.md)). Values that resemble the dictionary compress to fewer bytes once it is set, so a deployment benefits by sending samples of its typical values as the dictionary before it writes most of its data. A value condition on a small value keeps its length check, so values under the minimum stay cheap to compare. A store reads compressed puts and raw puts alike.

## Commits

One goroutine commits every write. It takes the first waiting write, collects the writes that arrive within the next 2 ms or until they hold 16 MiB, and commits them together, so they share the two syncs of one commit (see [Limits](limits.md)). The writes of one connection that are whole in the server's read buffer of 64 KiB behind a write enter that write's commit with it, in their order. The server sends a write's reply after the commit's syncs returned.

After each commit the goroutine starts a checkpoint beside later commits when one is due (see [Checkpoints](format.md#checkpoints)).

## Commands

`diskey backup -data-directory DIRECTORY -to DIRECTORY` writes a backup of a store's directory into an empty directory, `diskey backup -from HOST:PORT -password-file FILE -to DIRECTORY` takes one from a running server (see [Network Backup](backup.md#network-backup)), and `diskey verify DIRECTORY` checks a backup (see [Backup](backup.md)). `diskey hash` prints a password hash (see [Credentials](credentials.md)). `diskey make-job-keys` and `diskey forward` serve [Jobs](#jobs).

