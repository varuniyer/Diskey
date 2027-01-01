# Benchmarks

## Setup

The runs of Network Key-Value Stores and Larger Than Memory happened on 2026-12-28 CST, the runs of In-Process Stores on 2026-12-27 CST, and every other run on 2026-12-25 and 2026-12-26 CST, with go-ycsb v1.0.3 on Fedora 45's kernel 7.3.9 with SELinux enforcing, in us-east-2. Each store kept its data on an ext4 file system on a 30 GB gp3 volume. The runs of Network Key-Value Stores and In-Process Stores loaded 500,000 records of 1 KB through 64 threads, and every rate in this page is in operations per second. Each later section states its own machines. The separate load generators of those sections ran in us-east-2c with their servers.

The runs of Network Key-Value Stores, its four-processor runs included, and of Larger Than Memory built Diskey from commit `18644fd`. Diskey's one-processor runs and its larger-than-memory runs had a `GOMAXPROCS` of at least 4 (see [Server](server.md)). The runs of In-Process Stores built Diskey from commit `1fb02a7`, and every other Diskey server was built from commit `58b67f1`. Every build used Go 1.27.5.

The tables of Network Key-Value Stores and In-Process Stores come from runs in which the store and go-ycsb shared one instance.

- Five instances each ran every store of a table, one store at a time. Each instance rotated the order of the stores by its `INDEX`, from 0 to 4 (see Rerunning).
- A server and go-ycsb talked over the loopback interface and ran on separate processors. A cgroup limited the server's processors and memory and turned its swap off.
- The one-processor runs used an m9g.xlarge. The server had 1 processor and 3,848,532 KiB of memory, which is the `MemTotal` of an m9g.medium, and go-ycsb had the other 3 processors.
- The in-process runs used the same instance, with the store and go-ycsb together on 1 processor under the same memory limit.
- The four-processor runs used an m9g.2xlarge. The server had 4 processors and 15,996,892 KiB of memory, which is the `MemTotal` of an m9g.xlarge, and go-ycsb had the other 4 processors.
- Before each store, the instance removed the previous data, synced, and dropped its page cache.
- A round ran each workload for 30 seconds. An instance's value for a cell is the mean of its rounds. Every rate in their tables is the mean ± the sample standard deviation of the five instances' values. `benchmark/results/ycsb.csv` also holds the lowest and highest instance value of each rate.

The matched settings of the network stores are these.

- The stores are Diskey, etcd 3.7.5, Valkey 9.2.2 built from its release archive with TLS, and Fedora 45's PostgreSQL 18.3. Valkey runs with `appendfsync always` (see [Comparison](comparison.md)). PostgreSQL keeps its default durability settings, takes `max_connections` 200, and takes a quarter of the server's memory limit as `shared_buffers`.
- Each server listens over TLS with a P-256 certificate from a per-instance certificate authority, and each client verifies the certificate against that authority. Every program uses its own default TLS version and cipher suites.
- Every acknowledged write reached the disk. Diskey commits through a group-commit window of 2 milliseconds, etcd syncs its write-ahead log by default, Valkey syncs on every write, and PostgreSQL syncs each commit by default.

### Workloads

The workloads are YCSB's six [core workloads](https://github.com/brianfrankcooper/YCSB/wiki/Core-Workloads), under the names that YCSB gives them. The table states what go-ycsb's files at v1.0.3 set. Each workload but Read latest chooses its records uniformly, and in YCSB's files at 0.17.0 the same five use a Zipfian distribution. A scan reads from 1 to 100 records, with each length equally likely.

| Workload | Operations | go-ycsb's file |
| --- | --- | --- |
| Update heavy | 50% reads and 50% updates | `workloada` |
| Read mostly | 95% reads and 5% updates | `workloadb` |
| Read only | 100% reads | `workloadc` |
| Read latest | 95% reads, which favor the newest records, and 5% inserts | `workloadd` |
| Short ranges | 95% scans and 5% inserts | `workloade` |
| Read-modify-write | 50% reads and 50% updates that read the record first | `workloadf` |

## Network Key-Value Stores

Each store started with a fresh load on each instance. The one-processor runs took five rounds, and a round ran Update heavy, Read mostly, Read only, Read-modify-write, Read latest, and Short ranges in turn, each at 1 thread and then at 64 threads. The results of Short ranges list Diskey, etcd, and PostgreSQL, because go-ycsb's Redis binding returns `scan is not supported` from `Scan` (`db/redis/db.go`, line 107). The highest CPU of go-ycsb's three processors was 62 percent in any one-processor run.

### One Thread

| Store | Update heavy | Read mostly | Read only | Read latest | Read-modify-write |
| --- | --- | --- | --- | --- | --- |
| Diskey | 269 ± 1 | 2,565 ± 19 | 57,994 ± 892 | 2,578 ± 25 | 401 ± 1 |
| etcd | 1,024 ± 5 | 4,613 ± 40 | 8,039 ± 86 | 4,669 ± 28 | 1,435 ± 7 |
| Valkey | 713 ± 11 | 6,540 ± 43 | 57,948 ± 533 | 6,578 ± 40 | 1,098 ± 3 |
| PostgreSQL | 1,920 ± 22 | 12,420 ± 107 | 41,769 ± 222 | 13,400 ± 41 | 2,897 ± 18 |

Short ranges reached 1,881 ± 13 for Diskey, 38 ± 1 for etcd, and 4,323 ± 132 for PostgreSQL.

### 64 Threads

| Store | Update heavy | Read mostly | Read only | Read latest | Read-modify-write |
| --- | --- | --- | --- | --- | --- |
| Diskey | 14,395 ± 89 | 73,585 ± 1,375 | 113,736 ± 2,352 | 83,251 ± 1,044 | 20,058 ± 189 |
| etcd | 3,487 ± 57 | 6,913 ± 113 | 12,822 ± 232 | 7,008 ± 99 | 4,284 ± 98 |
| Valkey | 12,527 ± 193 | 17,081 ± 62 | 152,024 ± 1,700 | 16,850 ± 70 | 13,395 ± 127 |
| PostgreSQL | 15,627 ± 251 | 24,043 ± 594 | 26,172 ± 428 | 25,433 ± 710 | 19,494 ± 766 |

Short ranges reached 9,824 ± 72 for Diskey, 44 ± 2 for etcd, and 5,331 ± 101 for PostgreSQL.

### Load Speed

| Store | Inserts per second |
| --- | --- |
| Diskey | 7,543 ± 63 |
| etcd | 2,488 ± 22 |
| Valkey | 10,460 ± 200 |
| PostgreSQL | 14,618 ± 678 |

### Four Processors

A server with 4 processors ran every workload but Short ranges at 64 threads, three rounds each on a fresh load. These rates come from a larger server and three rounds, so they compare only with each other. The second table gives the highest CPU of go-ycsb's four processors in any round of the five instances.

| Store | Update heavy | Read mostly | Read only | Read latest | Read-modify-write |
| --- | --- | --- | --- | --- | --- |
| Diskey | 14,633 ± 103 | 116,272 ± 2,306 | 337,493 ± 4,557 | 127,000 ± 1,405 | 21,399 ± 166 |
| etcd | 9,956 ± 79 | 14,530 ± 231 | 32,503 ± 819 | 14,475 ± 251 | 10,301 ± 72 |
| Valkey | 14,367 ± 261 | 18,755 ± 52 | 155,231 ± 2,537 | 18,689 ± 106 | 15,621 ± 254 |
| PostgreSQL | 20,281 ± 107 | 109,922 ± 2,312 | 119,318 ± 1,425 | 115,205 ± 1,751 | 14,582 ± 274 |

| Store | Update heavy | Read mostly | Read only | Read latest | Read-modify-write |
| --- | --- | --- | --- | --- | --- |
| Diskey | 2% | 26% | 70% | 26% | 3% |
| etcd | 7% | 13% | 31% | 13% | 7% |
| Valkey | 2% | 2% | 49% | 2% | 2% |
| PostgreSQL | 6% | 51% | 54% | 52% | 5% |

### p99 Latency by GOMAXPROCS

Diskey's one-processor runs of Network Key-Value Stores had a `GOMAXPROCS` of 4. Five more instances ran them with a `GOMAXPROCS` of 1, from the same commit and for five rounds each. The table shows the p99 at 64 threads in ms under each setting, as the median of its 25 rounds. Short ranges gives the p99 of scans, and every other workload gives the p99 of reads.

| GOMAXPROCS | Update heavy | Read mostly | Read only | Read latest | Short ranges | Read-modify-write |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 2.7 | 6.8 | 1.3 | 6.2 | 30.5 | 2.0 |
| 4 | 1.1 | 2.7 | 12.2 | 1.4 | 25.3 | 1.6 |

## Larger Than Memory

Diskey and PostgreSQL each held 10,000,000 records of 1 KB, about 10 GB, under the one-processor limits of Network Key-Value Stores, so most of the records stayed out of memory. The records exceed etcd's 8 GiB backend quota, and Valkey keeps its data in memory, so both are left out. Each of five instances was an m9g.xlarge with a 60 GB gp3 volume. Each store took a fresh load and then ran Update heavy, Read mostly, Read only, Read-modify-write, and Short ranges in turn at 64 threads, three 30-second rounds each. go-ycsb chose the records uniformly. The server settings are those of Network Key-Value Stores, and Diskey keeps its default node cache.

| Store | Update heavy | Read mostly | Read only | Short ranges | Read-modify-write |
| --- | --- | --- | --- | --- | --- |
| Diskey | 5,114 ± 29 | 3,213 ± 39 | 3,278 ± 111 | 325 ± 12 | 3,787 ± 85 |
| PostgreSQL | 1,921 ± 37 | 2,126 ± 71 | 2,638 ± 53 | 56 ± 2 | 2,910 ± 93 |

The load ran through 64 threads.

| Store | Inserts per second |
| --- | --- |
| Diskey | 7,490 ± 117 |
| PostgreSQL | 12,731 ± 108 |

## In-Process Stores

Each store ran inside the go-ycsb process with a sync on every acknowledged write. Each instance ran five rounds at 64 threads followed by five rounds at 1 thread, and the CPU readings in the raw results are those of the one processor. The rows use these settings.

- The Diskey rows use the `store` package with its 2-millisecond group-commit window and two syncs per commit.
- The bbolt rows write through `Batch` with the default maximum delay of 10 milliseconds, so its 1-thread rates follow that delay.
- The Badger rows set `sync_writes` on, and an update that conflicts starts again.
- The Pebble rows use version 1.1.5 with default options and `pebble.Sync` on every write.
- The SQLite rows use Fedora 45's SQLite 3.54.1 with a write-ahead log and `synchronous=FULL`, one connection per thread, and a busy timeout of 60 seconds. The binding holds a lock across each write outside a transaction.

### One Thread

| Store | Update heavy | Read mostly | Read only | Read latest | Short ranges | Read-modify-write |
| --- | --- | --- | --- | --- | --- | --- |
| Diskey | 269 ± 1 | 2,639 ± 21 | 188,823 ± 6,460 | 2,639 ± 21 | 1,980 ± 38 | 402 ± 1 |
| bbolt | 166 ± 0 | 1,650 ± 6 | 319,158 ± 8,135 | 1,644 ± 11 | 1,448 ± 8 | 249 ± 2 |
| Badger | 723 ± 6 | 4,483 ± 52 | 14,886 ± 890 | 6,490 ± 59 | 109 ± 7 | 1,089 ± 6 |
| Pebble | 760 ± 8 | 6,602 ± 27 | 67,142 ± 2,235 | 7,950 ± 23 | 3,903 ± 71 | 1,152 ± 3 |
| SQLite | 1,962 ± 6 | 15,492 ± 109 | 65,810 ± 1,976 | 15,664 ± 50 | 3,132 ± 114 | 2,906 ± 4 |

### 64 Threads

| Store | Update heavy | Read mostly | Read only | Read latest | Short ranges | Read-modify-write |
| --- | --- | --- | --- | --- | --- | --- |
| Diskey | 13,861 ± 153 | 48,238 ± 1,565 | 180,714 ± 9,563 | 64,956 ± 4,719 | 5,638 ± 103 | 20,296 ± 357 |
| bbolt | 2,232 ± 3 | 21,534 ± 182 | 322,923 ± 9,386 | 85,544 ± 216 | 12,152 ± 325 | 3,342 ± 3 |
| Badger | 17,144 ± 354 | 68,956 ± 1,712 | 147,388 ± 2,009 | 109,655 ± 1,230 | 1,366 ± 27 | 25,936 ± 375 |
| Pebble | 19,691 ± 162 | 30,116 ± 1,078 | 75,696 ± 1,716 | 54,579 ± 799 | 7,110 ± 199 | 24,363 ± 206 |
| SQLite | 2,010 ± 5 | 19,584 ± 50 | 67,644 ± 1,960 | 19,234 ± 33 | 3,152 ± 112 | 3,010 ± 5 |

Badger's rates fell across the five rounds at 64 threads. Its rate on Read only fell from between 242,000 and 249,000 in round 1 to between 14,500 and 15,900 in round 5 on the five instances, where the processor's I/O wait read 93 to 94 percent. A Badger cell therefore depends on the number of rounds.

### Load Speed

| Store | Inserts per second |
| --- | --- |
| Diskey | 7,098 ± 41 |
| bbolt | 4,159 ± 7 |
| Badger | 10,468 ± 14 |
| Pebble | 22,190 ± 23 |
| SQLite | 998 ± 1 |

### Diskey In-Process and over TLS

The in-process row runs the store and go-ycsb together on one processor. The TLS row gives the server one processor, on which it runs with a `GOMAXPROCS` of 4, and runs go-ycsb on three others of the same instance.

| Path | Update heavy | Read mostly | Read only | Read latest | Short ranges | Read-modify-write |
| --- | --- | --- | --- | --- | --- | --- |
| In-process | 13,861 ± 153 | 48,238 ± 1,565 | 180,714 ± 9,563 | 64,956 ± 4,719 | 5,638 ± 103 | 20,296 ± 357 |
| Over TLS | 14,395 ± 89 | 73,585 ± 1,375 | 113,736 ± 2,352 | 83,251 ± 1,044 | 9,824 ± 72 | 20,058 ± 189 |

## Syncs per Acknowledged Update

A run of 500 updates from one thread counted the server's sync calls after a load of 500,000 records. bbolt's run held 300 updates. Diskey, Valkey, and etcd ran on an m9g.medium under `strace -f --seccomp-bpf`, which stops a server at its sync calls alone, with go-ycsb on an m9g.large. bbolt and Badger ran inside go-ycsb on an m9g.medium under `strace`.

- Diskey made 2.00 `fsync` calls per update, with a mean of 2.65 ms each.
- Valkey made 1.00 `fdatasync` call per update, with a mean of 2.68 ms.
- etcd made 1.04 `fdatasync` calls per update.
- bbolt made 2.00 `fdatasync` calls per update.
- Badger made 0.01 `fsync` calls per update and wrote through files opened with `O_DSYNC`.

A run of 8,000 updates from 16 threads made 0.125 syncs per update for Diskey and Valkey and 0.46 for etcd.

## Extended Operations

The basic operations are get, put, delete, and an ordered scan, and the extended operations are every other operation of Diskey. The extended runs used 500,000 records of 1 KB under the keys `tenant/<n>/item/<id>`, with 100 tenants of 5,000 items each. Each case ran for 15 seconds at 1 thread and at 64 threads over TLS. The Diskey server ran on an m9g.medium with a load generator of its own, an m9g.large. Each case runs in up to two variants for the same task. The `extended` variant uses Diskey's extended operation. The `plain` variant uses the basic operations alone. Get, put, and delete are one frame in both variants, so the `extended` and `plain` variants are the same operation for them and the tables list one Diskey result.

The bytes are per operation and come from the server's network counters at 1 thread, where "in" is what the server received and "out" is what it sent. The saved column is the `plain` variant's total minus the `extended` variant's total. The `plain` batch reads the item and the counter and writes both, and it gives up the atomicity of the single batch.

| Operation | extended in | extended out | plain in | plain out | Saved against plain |
| --- | --- | --- | --- | --- | --- |
| get | 113 | 1,093 | 113 | 1,093 | 0 |
| multiget | 635 | 15,284 | 2,260 | 16,795 | 3,136 |
| put | 1,108 | 87 | 1,108 | 87 | 0 |
| delete | 104 | 87 | 104 | 87 | 0 |
| exists | 113 | 89 | 113 | 1,093 | 1,004 |
| listkeys | 108 | 3,384 | 203 | 104,072 | 100,783 |
| limit | 160 | 10,454 | 10,089 | 5,197,270 | 5,196,745 |
| reverse | 160 | 10,454 | 9,982 | 5,197,314 | 5,196,682 |
| cursor | 227 | 104,072 | 5,386 | 2,702,721 | 2,603,808 |
| count | 104 | 87 | 184 | 165,512 | 165,505 |
| groupcount | 95 | 2,383 | 32,547 | 16,538,484 | 16,568,553 |
| condget | 113 | 89 | 113 | 1,093 | 1,004 |
| batch | 1,288 | 1,192 | 1,426 | 1,364 | 310 |
| lease | 114 | 87 | 185 | 172 | 156 |
| rangescan | 231 | 104,080 | 403 | 104,208 | 300 |
| rangedelete | 135 | 124 | 491 | 535 | 767 |
| conditionversion | 145 | 99 | 318 | 273 | 347 |
| conditionvalue | 1,149 | 99 | 318 | 1,277 | 347 |
| conditionrange | 170 | 99 | 334 | 3,568 | 3,633 |
| putprevious | 1,108 | 1,100 | 1,221 | 1,180 | 193 |
| deleteprevious | 104 | 1,100 | 217 | 1,180 | 193 |

The next table gives rates in operations per second and latencies in milliseconds. A batch at 64 threads can fail its condition, because 64 threads update the same 100 counters at once.

| Operation | Variant | Rate at 1 thread | p50 at 1 thread | p99 at 1 thread | Rate at 64 threads | p50 at 64 threads | p99 at 64 threads |
| --- | --- | --- | --- | --- | --- | --- | --- |
| get | extended | 8,348 | 0.11 | 0.18 | 148,384 | 0.41 | 0.89 |
| multiget | extended | 5,848 | 0.16 | 0.33 | 22,626 | 2.73 | 7.63 |
| multiget | plain | 432 | 2.27 | 2.80 | 8,039 | 7.82 | 15.73 |
| put | extended | 133 | 7.50 | 7.80 | 7,483 | 8.76 | 15.39 |
| delete | extended | 134 | 7.46 | 7.70 | 7,940 | 8.03 | 8.89 |
| exists | extended | 8,876 | 0.11 | 0.16 | 178,369 | 0.35 | 0.57 |
| exists | plain | 4,753 | 0.11 | 0.76 | 131,551 | 0.42 | 1.24 |
| listkeys | extended | 7,761 | 0.12 | 0.20 | 53,316 | 0.90 | 8.20 |
| listkeys | plain | 2,333 | 0.38 | 0.85 | 5,449 | 11.73 | 25.34 |
| limit | extended | 6,955 | 0.14 | 0.23 | 41,399 | 1.38 | 7.67 |
| limit | plain | 60 | 13.51 | 30.96 | 89 | 772.58 | 1,408.89 |
| reverse | extended | 6,636 | 0.14 | 0.24 | 40,326 | 1.41 | 8.00 |
| reverse | plain | 59 | 13.58 | 30.94 | 90 | 767.27 | 1,319.32 |
| cursor | extended | 2,308 | 0.38 | 0.91 | 5,409 | 11.83 | 25.62 |
| cursor | plain | 119 | 6.70 | 16.82 | 151 | 420.48 | 849.92 |
| count | extended | 7,503 | 0.13 | 0.18 | 34,520 | 1.58 | 9.00 |
| count | plain | 1,215 | 0.69 | 4.13 | 1,880 | 28.19 | 71.95 |
| groupcount | extended | 1,228 | 0.81 | 0.90 | 1,398 | 46.12 | 58.29 |
| groupcount | plain | 11 | 105.68 | 113.30 | 19 | 3,388.93 | 4,758.71 |
| condget | extended | 9,036 | 0.11 | 0.14 | 199,844 | 0.32 | 0.49 |
| condget | plain | 9,047 | 0.11 | 0.15 | 142,331 | 0.42 | 0.79 |
| batch | extended | 128 | 7.78 | 8.14 | 6,661 | 9.54 | 22.16 |
| batch | plain | 66 | 15.22 | 15.66 | 3,584 | 17.68 | 48.72 |
| lease | extended | 134 | 7.47 | 7.71 | 8,024 | 7.95 | 8.41 |
| lease | plain | 179 | 7.63 | 7.96 | 111,657 | 0.21 | 10.71 |
| rangescan | extended | 2,320 | 0.39 | 0.79 | 5,453 | 11.71 | 25.40 |
| rangescan | plain | 1,447 | 0.65 | 1.22 | 5,071 | 10.28 | 25.10 |
| rangedelete | extended | 134 | 7.49 | 7.72 | 7,022 | 9.05 | 9.67 |
| rangedelete | plain | 130 | 7.67 | 7.96 | 6,527 | 9.38 | 26.34 |
| conditionversion | extended | 134 | 7.47 | 7.74 | 7,887 | 8.06 | 8.58 |
| conditionversion | plain | 129 | 7.73 | 7.96 | 7,336 | 8.67 | 9.33 |
| conditionvalue | extended | 134 | 7.47 | 7.69 | 7,679 | 8.24 | 9.90 |
| conditionvalue | plain | 130 | 7.70 | 7.99 | 7,239 | 8.77 | 9.58 |
| conditionrange | extended | 134 | 7.47 | 7.71 | 7,788 | 8.19 | 8.60 |
| conditionrange | plain | 129 | 7.73 | 8.14 | 6,731 | 9.19 | 20.79 |
| putprevious | extended | 133 | 7.51 | 7.77 | 7,092 | 9.00 | 28.07 |
| putprevious | plain | 129 | 7.72 | 8.04 | 6,532 | 9.36 | 38.27 |
| deleteprevious | extended | 132 | 7.60 | 7.89 | 7,881 | 8.06 | 9.66 |
| deleteprevious | plain | 126 | 7.93 | 8.23 | 7,583 | 8.38 | 9.05 |
| sequence | extended | 9,299 | 0.10 | 0.18 | 256,387 | 0.23 | 0.36 |

The operations added by the range, condition, previous-value, and sequence frames run as follows.

- `rangescan` reads 100 entries from the end of one tenant into the start of the next. The `plain` variant makes two scans.
- `rangedelete` removes the 10 keys under one prefix, and each of the 10,000 prefixes goes once. The `plain` variant scans the keys and deletes them in one batch. The 64-thread run of the `extended` variant used up the 100,000 keys in under 2 seconds.
- `conditionversion`, `conditionvalue`, and `conditionrange` each guard a counter increment with one condition inside `Batch`: a held key's version, an item's value, and the absence of any change to 100 keys since a sequence number. The `plain` variant reads what the condition tests, then reads and writes the counter, and gives up the atomicity.
- `putprevious` and `deleteprevious` return the replaced or removed value. The `plain` variant reads the key first.
- `sequence` reads the current sequence number and has one variant, so the bytes table leaves it out. One call sent 79 bytes and received 87 bytes.

## Read Buffers

The server reads each value into its reply and keeps one reply buffer of at most 256 KiB and one frame buffer for each connection (see [Limits](limits.md)). These runs differ from the runs above in setup, so their rates stay apart from those tables.

- The server ran at commit `58b67f1` on an m9g.xlarge, on one processor (`taskset -c 0`) with plain loopback and a data directory on memory-backed storage, so every sync cost nothing. go-ycsb ran on the three other processors, and each run lasted 30 seconds after a load of 500,000 records of ten 100-byte fields.
- Each cell is the mean of five runs, with the minimum and maximum in parentheses.

| workload, threads | operations per second | p50, ms | p99, ms | bytes allocated per operation | collector's share of the Go runtime's CPU time | peak PSS, MB |
|---|---|---|---|---|---|---|
| Read only, 64 | 140,124 (139,006 to 142,134) | 0.43 (0.43 to 0.44) | 1.12 (1.11 to 1.13) | 1,518 | 2.3% (2.2 to 2.3) | 333 (330 to 336) |
| Read only, 256 | 136,247 (135,104 to 137,338) | 1.83 (1.81 to 1.84) | 4.29 (4.23 to 4.38) | 1,470 | 1.9% (1.9 to 2.0) | 384 (381 to 387) |
| Short ranges, 64 | 12,439 (12,352 to 12,519) | 4.91 (4.88 to 4.93) | 13.60 (13.54 to 13.67) | 63,644 | 7.5% (7.4 to 7.5) | 463 (459 to 467) |
| Short ranges, 256 | 12,404 (12,285 to 12,514) | 20.38 (20.19 to 20.59) | 39.40 (38.81 to 39.87) | 62,191 | 7.1% (7.0 to 7.1) | 628 (623 to 635) |

## Errors

The go-ycsb runs behind the tables above set go-ycsb's `finishoperations`, which lets in-flight operations finish, and retry Badger conflicts. Their only errors were Valkey's scans in Short ranges, which go-ycsb's Redis binding rejects. The extended runs recorded 3 failed batch conditions for the `extended` variant at 64 threads.

Separate runs without those two settings counted errors from two sources.

- etcd's run of Update heavy counts one error for each thread. `cmd/benchmark` ends go-ycsb with a signal, which cancels each thread's in-flight operation with `context canceled`. A run at 1 thread counted 1 such error and a run at 64 threads counted 64.
- Badger's runs of Update heavy, Read mostly, and Read-modify-write at 64 threads counted 35, 1, and 31 `Transaction Conflict. Please retry` errors after one load, and 37, 29, and 30 after a second load. The errors occur because the binding's update reads and writes a record in one optimistic transaction and gives up on a conflict. The patch retries on `badger.ErrConflict`.

## Rerunning

The `benchmark` command in `benchmark/cmd/benchmark` starts the instances and runs each plan, and `go -C benchmark run ./cmd/benchmark ec2` creates and removes its EC2 resources. The command reads the subnet of the instances from `SUBNET` and the lifetime of each instance from `LIFETIME_MINUTES`. Each instance clones this repository from GitHub, so GitHub must hold the commit that the command names.

For the tables of Network Key-Value Stores and In-Process Stores, `ec2 server COMMIT 127.0.0.1 TYPE NAME INDEX loopback DESIGN` starts an instance that runs `benchmark loopback INDEX DESIGN` in a systemd unit, where DESIGN is `one-processor`, which also runs the in-process stores, or `four-processor` or `larger-than-memory`. A `larger-than-memory` instance takes `SERVER_VOLUME_GB=60`. Each result line reaches the instance's console, and the line `YB The loopback run of instance INDEX is done.` ends the run. One `one-processor` instance ran for about 5 hours, and one `four-processor` instance for about 35 minutes.

`benchmark/results/ycsb.csv`, `benchmark/results/extended.csv`, and `benchmark/results/readbuffers.csv` summarize the console results. The go-ycsb bindings are in `benchmark/ycsb`, and `benchmark/go-ycsb.patch` and `benchmark/go-ycsb-sql.patch` hold the changes to go-ycsb that the runs used (see [Layout](layout.md)). The server and its protocol are documented in [Protocol](protocol.md) and [Credentials](credentials.md).
