# Diskey

<p><img src="docs/logo.svg" alt="The logo shows a blue floppy disk with a gold key on its label." height="220"></p>

Diskey is a key-value store written in Go. It keeps its keys and values in a B+tree on disk behind a write-ahead log, and its code imports Go's standard library and my PBKDF2-passwords package alone. A server puts the store on a network for several projects, each with a credential that reaches only its own keys, and a Go client and a Python client speak to it. Beyond get, put, and delete, it offers range scan and range delete, scans without values, counts of keys and counts grouped by a delimiter or a length, multi-key writes that apply together, put and delete that return the previous value, add in the batch, conditions on a key's version, its value, or a range, a lease that one owner holds until it expires, a request for the last sequence number, and reads from a held snapshot. It can serve Prometheus metrics.

The server compresses values of 256 bytes or more with deflate by default. A client's read set commits a transaction's writes only while every read still holds. Diskey runs as one server on one machine, and a backup over the network copies its store to another machine. The tests check that an acknowledged commit survives a power cut, on a model of the disk and on ext4 and XFS. Its memory holds a node cache and the changes since the last checkpoint.

## Motivation

I wanted a key-value server whose own source decides which system calls it may make. [sealed-Go-Linux](https://github.com/varuniyer/sealed-Go-Linux) derives a filter of those calls from this repository's Go source at each image build. It runs the server under that filter, as a user of its own that writes its data directory alone (see its [Services](https://github.com/varuniyer/sealed-Go-Linux/blob/main/docs/hardening.md#services)). I also wanted extended operations that take fewer bytes on the network than the basic operations, which are get, put, delete, and scan. The benchmarks compare 18 extended operations with plain variants, which use the basic operations alone (see [Extended Operations](docs/benchmarks.md#extended-operations)). Each of the 18 took fewer bytes than its plain variant.

## Quickstart

You need git, Go 1.27 or later, and Python 3.13. The server builds for macOS and for Linux on arm64 and amd64. The steps run the server on a loopback address over plain TCP (see [Server](docs/server.md) for TLS).

`go install github.com/varuniyer/Diskey@latest` installs the server without a checkout. Go names that binary `Diskey`, after the module's path, and it takes the arguments of the steps' `./diskey`.

1. Clone this repository:
   ```
   git clone https://github.com/varuniyer/Diskey
   cd Diskey
   ```
2. Build the server and hash an administrative password, which `diskey hash` reads from your terminal with the echo off (see [Credentials](docs/credentials.md)):
   ```
   go build -o diskey
   ./diskey hash > admin-password-hash
   ```
3. Start the server on a new directory. Its first log line names `127.0.0.1:7001`:
   ```
   mkdir data
   ./diskey -data-directory data -admin-password-hash admin-password-hash
   ```
4. Install the Python client from the checkout in a second terminal. `pip install "git+https://github.com/varuniyer/Diskey@<commit>#subdirectory=clients/python"` installs it from a commit without a checkout:
   ```
   pip install ./clients/python
   ```
5. In Python, create a project's credential as `admin`, then write and read a key as the project (see [Protocol](docs/protocol.md) for every operation):
   ```python
   import getpass
   import diskey

   with diskey.Client("127.0.0.1", 7001, "admin", getpass.getpass("Administrative password: ")) as admin:
       admin.set_credential("example", getpass.getpass("New password of example: "))

   with diskey.Client("127.0.0.1", 7001, "example", getpass.getpass("Password of example: ")) as client:
       version = client.put(b"greeting", b"hello")
       print(client.get(b"greeting"), version)
   ```

## Comparison

The table compares Diskey with etcd v3.7.5, FoundationDB 8.0.1, TiKV v8.5.8, Amazon DynamoDB (API version 2012-08-10), and Valkey 9.2.2. The page [Comparison](docs/comparison.md) holds the definition of each row, the source of each cell, and each server's language and way of running.

### Reads

| Row | Diskey | etcd | FoundationDB | TiKV | Amazon DynamoDB | Valkey |
| --- | --- | --- | --- | --- | --- | --- |
| Version with a read | ✅ | ✅ | ❌ | ✅ | ❌ | ❌ |
| Read of several keys | ✅ | ✅ | ❌ | ✅ | ✅ | ✅ |
| Unchanged value left out | ✅ | ✅ | ❌ | ❌ | ❌ | ❌ |
| Snapshot reads | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| Watch | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ |

### Scans

| Row | Diskey | etcd | FoundationDB | TiKV | Amazon DynamoDB | Valkey |
| --- | --- | --- | --- | --- | --- | --- |
| Range scan | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Scan without values | ✅ | ✅ | ❌ | ✅ | ✅ | ✅ |
| Scan limit | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| Reverse scan | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| Scan from a named key | ✅ | ✅ | ✅ | ✅ | ✅ | ❌ |
| More-keys flag | ✅ | ✅ | ✅ | ❌ | ❌ | ❌ |

### Counts

| Row | Diskey | etcd | FoundationDB | TiKV | Amazon DynamoDB | Valkey |
| --- | --- | --- | --- | --- | --- | --- |
| Count of keys | ✅ | ✅ | ❌ | ✅ | ✅ | ❌ |
| Count grouped by a delimiter | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |
| Count grouped by a length | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |

### Writes

| Row | Diskey | etcd | FoundationDB | TiKV | Amazon DynamoDB | Valkey |
| --- | --- | --- | --- | --- | --- | --- |
| Multi-key writes apply together | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Condition on a key's version | ✅ | ✅ | ❌ | ❌ | ❌ | ❌ |
| Condition on a key's value | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Condition on a range | ✅ | ✅ | ✅ | ❌ | ❌ | ❌ |
| Delete in the batch | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Add in the batch | ✅ | ❌ | ✅ | ❌ | ✅ | ✅ |
| Conflict check of reads | ✅ | ✅ | ✅ | ❌ | ❌ | ✅ |
| Delete of a range | ✅ | ✅ | ✅ | ✅ | ❌ | ❌ |
| Write returns the previous value | ✅ | ✅ | ❌ | ✅ | ✅ | ✅ |
| Lists and sets | ❌ | ❌ | ❌ | ❌ | ✅ | ✅ |

### Expiry

| Row | Diskey | etcd | FoundationDB | TiKV | Amazon DynamoDB | Valkey |
| --- | --- | --- | --- | --- | --- | --- |
| Put with a time to live | ❌ | ✅ | ❌ | ✅ | ✅ | ✅ |
| Expiry instant in the reply | ✅ | ❌ | ❌ | ❌ | ❌ | ❌ |

### Servers

| Row | Diskey | etcd | FoundationDB | TiKV | Amazon DynamoDB | Valkey |
| --- | --- | --- | --- | --- | --- | --- |
| A copy that follows writes | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Backup over the network | ✅ | ✅ | ✅ | ✅ | ✅ | ✅ |
| A write waits for the copy | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Automatic failover | ❌ | ✅ | ✅ | ✅ | ✅ | ✅ |
| Sharding | ❌ | ❌ | ✅ | ✅ | ✅ | ✅ |
| Credential limited to its own keys | ✅ | ✅ | ❌ | ❌ | ✅ | ✅ |
| Data larger than memory | ✅ | ❌ | ✅ | ✅ | ✅ | ❌ |
| Prometheus metrics | ✅ | ✅ | ❌ | ✅ | ❌ | ❌ |

Among etcd, FoundationDB, TiKV, Amazon DynamoDB, and Valkey at the versions listed, only Diskey has ✅ in the rows for count grouped by a delimiter, count grouped by a length, and expiry instant in the reply.

## Benchmark

go-ycsb ran workloads A to F with 64 threads over 500,000 records of 1 KB against Diskey, etcd 3.7.5, Valkey 9.2.2 with `appendfsync always`, and PostgreSQL 18.3. Each server ran over TLS on one processor with 3.9 GB of memory and synced every acknowledged write, and go-ycsb ran on three other processors of the same instance over loopback. Each rate is the mean ± sample standard deviation across five instances, in operations per second, of each instance's mean over five 30-second runs.

| Store | A | B | C | D | F |
| --- | --- | --- | --- | --- | --- |
| Diskey | 14,395 ± 89 | 73,585 ± 1,375 | 113,736 ± 2,352 | 83,251 ± 1,044 | 20,058 ± 189 |
| etcd | 3,487 ± 57 | 6,913 ± 113 | 12,822 ± 232 | 7,008 ± 99 | 4,284 ± 98 |
| Valkey | 12,527 ± 193 | 17,081 ± 62 | 152,024 ± 1,700 | 16,850 ± 70 | 13,395 ± 127 |
| PostgreSQL | 15,627 ± 251 | 24,043 ± 594 | 26,172 ± 428 | 25,433 ± 710 | 19,494 ± 766 |

Workload E, the scan workload, reached 9,824 ± 72 for Diskey, 44 ± 2 for etcd, and 5,331 ± 101 for PostgreSQL, and go-ycsb's Redis binding returns an error for scans. At 64 threads PostgreSQL's rate was the highest of the four on workload A, Diskey's on workloads B, D, and E, and Valkey's on workload C, and Diskey's and PostgreSQL's rates on workload F were within one standard deviation of each other. At one thread Diskey's rate was the lowest of the four on workloads A, B, D, and F, where each of its writes waits for two syncs and a 2-millisecond group-commit window.

With 10,000,000 records, about 10 GB, under the same limits, Diskey and PostgreSQL ran workloads A, B, C, F, and E with uniformly chosen records.

| Store | A | B | C | E | F |
| --- | --- | --- | --- | --- | --- |
| Diskey | 5,114 ± 29 | 3,213 ± 39 | 3,278 ± 111 | 325 ± 12 | 3,787 ± 85 |
| PostgreSQL | 1,921 ± 37 | 2,126 ± 71 | 2,638 ± 53 | 56 ± 2 | 2,910 ± 93 |

The benchmark page holds the 1-thread and 64-thread runs, the load speeds, the in-process stores, which include SQLite, the four-processor runs, and the bytes that each extended operation saves (see [Benchmarks](docs/benchmarks.md)).

## Documentation

- [Server](docs/server.md) lists the server's flags and states how it commits.
- [Protocol](docs/protocol.md) states every frame that a client and the server exchange.
- [Credentials](docs/credentials.md) states what a project's credential and the administrative credential reach, and how they change while the server runs.
- [Go Client](docs/go-client.md) lists the Go client's calls, errors, read set, and scan options.
- [Python Client](docs/python-client.md) lists the Python client's calls and states how its read set records reads and commits them.
- [Operations](docs/operations.md) lists the reads and writes of the package and states what a version is.
- [File Formats and Recovery](docs/format.md) states the bytes of the log, the tree, and the value files and how the store checkpoints and recovers.
- [Durability](docs/durability.md) states the store's durability claim and the tests behind it.
- [Backup](docs/backup.md) states what a backup of the store is, how to take one over the network, and which functions write and verify one.
- [Limits](docs/limits.md) states what the store costs in memory, at its start, and at each commit and checkpoint, and the server's limits on connections and frames.
- [Comparison](docs/comparison.md) cites the source of each cell of the comparison table and defines its rows.
- [Benchmarks](docs/benchmarks.md) states the setup of the go-ycsb runs and reports the 1-thread and 64-thread runs, the in-process stores, the four-processor runs, load speed, syncs, and the bytes and latency of each extended operation.
- [Layout](docs/layout.md) names the files of the repository.
