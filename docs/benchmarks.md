# Benchmarks

## Setup

The runs of Network Key-Value Stores and In-Process Stores happened on 2026-12-27 CST, and every other run on 2026-12-25 and 2026-12-26 CST, with go-ycsb v1.0.3 on Fedora 45's kernel 7.3.9 with SELinux enforcing, in us-east-2. Each store kept its data on an ext4 file system on a 30 GB gp3 volume. The runs of Network Key-Value Stores and In-Process Stores loaded 500,000 records of 1 KB through 64 threads, and every rate in this page is in operations per second. Each later section states its own machines. The separate load generators of those sections ran in us-east-2c with their servers.

The runs of Network Key-Value Stores, its four-processor runs included, and of In-Process Stores built Diskey from commit `1fb02a7`, and every other Diskey server was built from commit `58b67f1`, all with Go 1.27.5.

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

## Network Key-Value Stores

Each store started with a fresh load on each instance. The one-processor runs took five rounds, and a round ran workloads A, B, C, F, D, and E in turn, each at 1 thread and then at 64 threads. The workload E results list Diskey, etcd, and PostgreSQL, because go-ycsb's Redis binding returns `scan is not supported` from `Scan` (`db/redis/db.go`, line 107). The highest CPU of go-ycsb's three processors was 62 percent in any one-processor run.

### One Thread

| Store | A | B | C | D | F |
| --- | --- | --- | --- | --- | --- |
| Diskey | 269 ± 1 | 2,576 ± 8 | 58,208 ± 1,274 | 2,567 ± 24 | 400 ± 3 |
| etcd | 1,032 ± 5 | 4,674 ± 47 | 8,212 ± 105 | 4,723 ± 38 | 1,443 ± 7 |
| Valkey | 726 ± 14 | 6,595 ± 18 | 59,244 ± 899 | 6,552 ± 28 | 1,091 ± 14 |
| PostgreSQL | 1,900 ± 12 | 12,393 ± 210 | 42,706 ± 570 | 13,385 ± 77 | 2,904 ± 12 |

Workload E reached 1,878 ± 15 for Diskey, 40 ± 3 for etcd, and 4,451 ± 105 for PostgreSQL.

### 64 Threads

| Store | A | B | C | D | F |
| --- | --- | --- | --- | --- | --- |
| Diskey | 13,368 ± 199 | 32,529 ± 1,505 | 118,167 ± 4,245 | 67,869 ± 1,627 | 18,884 ± 167 |
| etcd | 3,467 ± 77 | 7,099 ± 167 | 13,159 ± 212 | 7,207 ± 144 | 4,392 ± 111 |
| Valkey | 12,380 ± 115 | 17,034 ± 156 | 154,532 ± 1,761 | 16,946 ± 56 | 13,380 ± 195 |
| PostgreSQL | 16,026 ± 306 | 24,764 ± 747 | 26,788 ± 476 | 26,242 ± 549 | 20,143 ± 881 |

Workload E reached 4,486 ± 63 for Diskey, 46 ± 3 for etcd, and 5,498 ± 169 for PostgreSQL.

### Load Speed

| Store | Inserts per second |
| --- | --- |
| Diskey | 7,508 ± 57 |
| etcd | 2,534 ± 74 |
| Valkey | 10,397 ± 54 |
| PostgreSQL | 15,251 ± 720 |

### Four Processors

A server with 4 processors ran workloads A, B, C, D, and F at 64 threads, three rounds each on a fresh load. These rates come from a larger server and three rounds, so they compare only with each other. The second table gives the highest CPU of go-ycsb's four processors in any round of the five instances.

| Store | A | B | C | D | F |
| --- | --- | --- | --- | --- | --- |
| Diskey | 14,726 ± 79 | 117,252 ± 1,041 | 318,276 ± 3,575 | 126,674 ± 1,461 | 21,394 ± 130 |
| etcd | 10,014 ± 55 | 14,620 ± 167 | 32,740 ± 680 | 14,690 ± 179 | 10,392 ± 70 |
| Valkey | 13,965 ± 185 | 18,685 ± 49 | 156,885 ± 1,426 | 18,654 ± 50 | 15,112 ± 301 |
| PostgreSQL | 20,353 ± 23 | 108,775 ± 4,098 | 119,126 ± 2,477 | 116,047 ± 1,764 | 14,504 ± 219 |

| Store | A | B | C | D | F |
| --- | --- | --- | --- | --- | --- |
| Diskey | 2% | 27% | 71% | 27% | 3% |
| etcd | 7% | 12% | 31% | 12% | 7% |
| Valkey | 2% | 2% | 49% | 2% | 2% |
| PostgreSQL | 6% | 52% | 55% | 53% | 5% |

## In-Process Stores

Each store ran inside the go-ycsb process with a sync on every acknowledged write. Each instance ran five rounds at 64 threads followed by five rounds at 1 thread, and the CPU readings in the raw results are those of the one processor. The rows use these settings.

- The Diskey rows use the `store` package with its 2-millisecond group-commit window and two syncs per commit.
- The bbolt rows write through `Batch` with the default maximum delay of 10 milliseconds, so its 1-thread rates follow that delay.
- The Badger rows set `sync_writes` on, and an update that conflicts starts again.
- The Pebble rows use version 1.1.5 with default options and `pebble.Sync` on every write.
- The SQLite rows use Fedora 45's SQLite 3.54.1 with a write-ahead log and `synchronous=FULL`, one connection per thread, and a busy timeout of 60 seconds. The binding holds a lock across each write outside a transaction.

### One Thread

| Store | A | B | C | D | E | F |
| --- | --- | --- | --- | --- | --- | --- |
| Diskey | 269 ± 1 | 2,639 ± 21 | 188,823 ± 6,460 | 2,639 ± 21 | 1,980 ± 38 | 402 ± 1 |
| bbolt | 166 ± 0 | 1,650 ± 6 | 319,158 ± 8,135 | 1,644 ± 11 | 1,448 ± 8 | 249 ± 2 |
| Badger | 723 ± 6 | 4,483 ± 52 | 14,886 ± 890 | 6,490 ± 59 | 109 ± 7 | 1,089 ± 6 |
| Pebble | 760 ± 8 | 6,602 ± 27 | 67,142 ± 2,235 | 7,950 ± 23 | 3,903 ± 71 | 1,152 ± 3 |
| SQLite | 1,962 ± 6 | 15,492 ± 109 | 65,810 ± 1,976 | 15,664 ± 50 | 3,132 ± 114 | 2,906 ± 4 |

### 64 Threads

| Store | A | B | C | D | E | F |
| --- | --- | --- | --- | --- | --- | --- |
| Diskey | 13,861 ± 153 | 48,238 ± 1,565 | 180,714 ± 9,563 | 64,956 ± 4,719 | 5,638 ± 103 | 20,296 ± 357 |
| bbolt | 2,232 ± 3 | 21,534 ± 182 | 322,923 ± 9,386 | 85,544 ± 216 | 12,152 ± 325 | 3,342 ± 3 |
| Badger | 17,144 ± 354 | 68,956 ± 1,712 | 147,388 ± 2,009 | 109,655 ± 1,230 | 1,366 ± 27 | 25,936 ± 375 |
| Pebble | 19,691 ± 162 | 30,116 ± 1,078 | 75,696 ± 1,716 | 54,579 ± 799 | 7,110 ± 199 | 24,363 ± 206 |
| SQLite | 2,010 ± 5 | 19,584 ± 50 | 67,644 ± 1,960 | 19,234 ± 33 | 3,152 ± 112 | 3,010 ± 5 |

Badger's rates fell across the five rounds at 64 threads. Its workload C rate fell from between 242,000 and 249,000 in round 1 to between 14,500 and 15,900 in round 5 on the five instances, where the processor's I/O wait read 93 to 94 percent. A Badger cell therefore depends on the number of rounds.

### Load Speed

| Store | Inserts per second |
| --- | --- |
| Diskey | 7,098 ± 41 |
| bbolt | 4,159 ± 7 |
| Badger | 10,468 ± 14 |
| Pebble | 22,190 ± 23 |
| SQLite | 998 ± 1 |

### Diskey In-Process and over TLS

The in-process row runs the store and go-ycsb together on one processor. The TLS row gives the server one processor and runs go-ycsb on three others of the same instance.

| Path | A | B | C | D | E | F |
| --- | --- | --- | --- | --- | --- | --- |
| In-process | 13,861 ± 153 | 48,238 ± 1,565 | 180,714 ± 9,563 | 64,956 ± 4,719 | 5,638 ± 103 | 20,296 ± 357 |
| Over TLS | 13,368 ± 199 | 32,529 ± 1,505 | 118,167 ± 4,245 | 67,869 ± 1,627 | 4,486 ± 63 | 18,884 ± 167 |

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

The next table gives rates in operations per second and latencies in microseconds. A batch at 64 threads can fail its condition, because 64 threads update the same 100 counters at once.

| Operation | Variant | Rate at 1 thread | p50 at 1 thread | p99 at 1 thread | Rate at 64 threads | p50 at 64 threads | p99 at 64 threads |
| --- | --- | --- | --- | --- | --- | --- | --- |
| get | extended | 8,348 | 113 | 178 | 148,384 | 415 | 894 |
| multiget | extended | 5,848 | 161 | 330 | 22,626 | 2,733 | 7,631 |
| multiget | plain | 432 | 2,268 | 2,798 | 8,039 | 7,817 | 15,726 |
| put | extended | 133 | 7,496 | 7,804 | 7,483 | 8,755 | 15,393 |
| delete | extended | 134 | 7,464 | 7,698 | 7,940 | 8,025 | 8,891 |
| exists | extended | 8,876 | 109 | 157 | 178,369 | 346 | 569 |
| exists | plain | 4,753 | 110 | 760 | 131,551 | 421 | 1,241 |
| listkeys | extended | 7,761 | 120 | 197 | 53,316 | 898 | 8,196 |
| listkeys | plain | 2,333 | 383 | 847 | 5,449 | 11,734 | 25,341 |
| limit | extended | 6,955 | 136 | 230 | 41,399 | 1,381 | 7,672 |
| limit | plain | 60 | 13,511 | 30,956 | 89 | 772,579 | 1,408,887 |
| reverse | extended | 6,636 | 142 | 242 | 40,326 | 1,405 | 8,003 |
| reverse | plain | 59 | 13,577 | 30,941 | 90 | 767,274 | 1,319,317 |
| cursor | extended | 2,308 | 382 | 913 | 5,409 | 11,826 | 25,623 |
| cursor | plain | 119 | 6,700 | 16,823 | 151 | 420,482 | 849,919 |
| count | extended | 7,503 | 129 | 184 | 34,520 | 1,578 | 8,999 |
| count | plain | 1,215 | 686 | 4,128 | 1,880 | 28,191 | 71,946 |
| groupcount | extended | 1,228 | 807 | 900 | 1,398 | 46,119 | 58,289 |
| groupcount | plain | 11 | 105,680 | 113,304 | 19 | 3,388,931 | 4,758,713 |
| condget | extended | 9,036 | 108 | 143 | 199,844 | 319 | 495 |
| condget | plain | 9,047 | 106 | 146 | 142,331 | 418 | 789 |
| batch | extended | 128 | 7,778 | 8,140 | 6,661 | 9,541 | 22,161 |
| batch | plain | 66 | 15,225 | 15,656 | 3,584 | 17,677 | 48,717 |
| lease | extended | 134 | 7,470 | 7,715 | 8,024 | 7,948 | 8,411 |
| lease | plain | 179 | 7,630 | 7,963 | 111,657 | 214 | 10,707 |
| rangescan | extended | 2,320 | 391 | 790 | 5,453 | 11,710 | 25,403 |
| rangescan | plain | 1,447 | 648 | 1,217 | 5,071 | 10,281 | 25,098 |
| rangedelete | extended | 134 | 7,485 | 7,716 | 7,022 | 9,051 | 9,673 |
| rangedelete | plain | 130 | 7,665 | 7,960 | 6,527 | 9,380 | 26,337 |
| conditionversion | extended | 134 | 7,471 | 7,736 | 7,887 | 8,063 | 8,578 |
| conditionversion | plain | 129 | 7,732 | 7,958 | 7,336 | 8,666 | 9,334 |
| conditionvalue | extended | 134 | 7,472 | 7,694 | 7,679 | 8,243 | 9,900 |
| conditionvalue | plain | 130 | 7,696 | 7,993 | 7,239 | 8,774 | 9,576 |
| conditionrange | extended | 134 | 7,472 | 7,707 | 7,788 | 8,192 | 8,595 |
| conditionrange | plain | 129 | 7,728 | 8,142 | 6,731 | 9,193 | 20,793 |
| putprevious | extended | 133 | 7,507 | 7,774 | 7,092 | 8,998 | 28,069 |
| putprevious | plain | 129 | 7,720 | 8,042 | 6,532 | 9,358 | 38,268 |
| deleteprevious | extended | 132 | 7,604 | 7,890 | 7,881 | 8,061 | 9,661 |
| deleteprevious | plain | 126 | 7,928 | 8,230 | 7,583 | 8,383 | 9,052 |
| sequence | extended | 9,299 | 103 | 177 | 256,387 | 228 | 365 |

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

| workload, threads | operations per second | p50, µs | p99, µs | bytes allocated per operation | collector's share of the Go runtime's CPU time | peak PSS, MB |
|---|---|---|---|---|---|---|
| C 64 | 140,124 (139,006 to 142,134) | 435 (428 to 439) | 1,116 (1,108 to 1,131) | 1,518 | 2.3% (2.2 to 2.3) | 333 (330 to 336) |
| C 256 | 136,247 (135,104 to 137,338) | 1,827 (1,812 to 1,841) | 4,295 (4,227 to 4,383) | 1,470 | 1.9% (1.9 to 2.0) | 384 (381 to 387) |
| E 64 | 12,439 (12,352 to 12,519) | 4,906 (4,879 to 4,935) | 13,596 (13,543 to 13,671) | 63,644 | 7.5% (7.4 to 7.5) | 463 (459 to 467) |
| E 256 | 12,404 (12,285 to 12,514) | 20,383 (20,191 to 20,591) | 39,397 (38,815 to 39,871) | 62,191 | 7.1% (7.0 to 7.1) | 628 (623 to 635) |

## Synchronous Writes

### Across Two Instances

A primary started with `-synchronous-replicas 1` waits for a replica on a second instance before it acknowledges a write, and a primary without the option acknowledges a write once its own commit syncs. The primary and the replica were m9g.medium instances in us-east-2c with a 30 GB gp3 volume each, and an m9g.large load generator wrote 100-byte values from 1, 64, or 256 connections over TLS for 10 seconds. The replica connected over TLS as well, since plain TCP serves loopback only. Each of the five rounds started fresh servers and ran the asynchronous primary at the three connection counts and then the synchronous one, and every cell reports the mean with the minimum and maximum in parentheses. The Ratio column divides the two means of a row, and the last two columns give the median and 99th-percentile latency in milliseconds, asynchronous first.

| Connections | Rate without the replica | Rate with it | Ratio | p50, ms | p99, ms |
| --- | --- | --- | --- | --- | --- |
| 1 | 133 (131 to 138) | 78 (77 to 78) | 0.58 | 7.5 to 12.9 | 7.8 to 13.3 |
| 64 | 7,952 (7,939 to 7,972) | 4,683 (4,674 to 4,694) | 0.59 | 8.0 to 13.7 | 8.6 to 14.1 |
| 256 | 28,779 (28,657 to 28,904) | 15,447 (15,287 to 15,655) | 0.54 | 8.7 to 16.5 | 12.7 to 19.1 |

Every write succeeded in the 30 runs.

### In One Process

`TestMeasureSynchronousWrites` in the server's package runs a primary with and without `-synchronous-replicas 1` and a replica of it in the same process, over plain TCP on the loopback interface. The runs used an m9g.large instance with 2 processors. Each cell is one run. Each run wrote 100-byte values for 3 seconds from 1, 64, or 256 connections. The disk rows kept both stores on the instance's ext4 file system on a gp3 volume, and the memory rows kept them on tmpfs, where a sync costs nothing.

| Store location | Connections | Rate without the replica | Rate with it | Ratio |
| --- | --- | --- | --- | --- |
| Disk | 1 | 136 | 78 | 0.57 |
| Disk | 64 | 8,049 | 3,385 | 0.42 |
| Disk | 256 | 26,882 | 14,517 | 0.54 |
| Memory | 1 | 470 | 456 | 0.97 |
| Memory | 64 | 24,983 | 23,079 | 0.92 |
| Memory | 256 | 66,359 | 67,720 | 1.02 |

The median latency at 1 connection rose from 7.4 to 12.8 milliseconds on disk and from 2.1 to 2.2 milliseconds in memory.

## Errors

The go-ycsb runs behind the tables above set go-ycsb's `finishoperations`, which lets in-flight operations finish, and retry Badger conflicts. Their only errors were Valkey's workload E scans, which go-ycsb's Redis binding rejects. The extended runs recorded 3 failed batch conditions for the `extended` variant at 64 threads.

Separate runs without those two settings counted errors from two sources.

- etcd's workload A counts one error for each thread. `cmd/benchmark` ends go-ycsb with a signal, which cancels each thread's in-flight operation with `context canceled`. A run at 1 thread counted 1 such error and a run at 64 threads counted 64.
- Badger's workload A, B, and F runs at 64 threads counted 35, 1, and 31 `Transaction Conflict. Please retry` errors after one load, and 37, 29, and 30 after a second load. The errors occur because the binding's update reads and writes a record in one optimistic transaction and gives up on a conflict. The patch retries on `badger.ErrConflict`.

## Rerunning

`DISKEY_MEASURE=1 TMPDIR=DIRECTORY go test -run TestMeasureSynchronousWrites -v .` in the server's package runs the synchronous-write measurements on the directory's file system.

The `benchmark` command in `benchmark/cmd/benchmark` starts the instances and runs each plan, and `go -C benchmark run ./cmd/benchmark ec2` creates and removes its EC2 resources. The command reads the subnet of the instances from `SUBNET` and the lifetime of each instance from `LIFETIME_MINUTES`. Each instance clones this repository from GitHub, so GitHub must hold the commit that the command names.

For the tables of Network Key-Value Stores and In-Process Stores, `ec2 server COMMIT 127.0.0.1 TYPE NAME INDEX loopback DESIGN` starts an instance that runs `benchmark loopback INDEX DESIGN` in a systemd unit, where DESIGN is `one-processor`, which also runs the in-process stores, or `four-processor`. Each result line reaches the instance's console, and the line `YB The loopback run of instance INDEX is done.` ends the run. One `one-processor` instance ran for about 5 hours, and one `four-processor` instance for about 35 minutes.

`benchmark/results/ycsb.csv`, `benchmark/results/extended.csv`, `benchmark/results/synchronous.csv`, and `benchmark/results/readbuffers.csv` summarize the console results. The go-ycsb bindings are in `benchmark/ycsb`, and `benchmark/go-ycsb.patch` and `benchmark/go-ycsb-sql.patch` hold the changes to go-ycsb that the runs used (see [Layout](layout.md)). The server and its protocol are documented in [Protocol](protocol.md) and [Credentials](credentials.md).
