# Protocol

A client speaks to the server over one TCP connection, inside TLS when the server has a certificate (see [Server](server.md)). This page states every byte of protocol version 1.

## Frames

Each side sends frames. A frame is a length of 4 bytes and then a body of that many bytes. Every integer on this page is unsigned and big-endian unless its row says signed. A byte string, written `bytes` below, is a length of 4 bytes and then that many bytes.

The client sends a first frame and then request frames. The server answers every frame with one reply frame, in the order in which the frames arrived, apart from [Backup](#backup-operation-20), which it answers with a reply frame for each part of the backup. A request carries everything that the server needs to answer it, so a client may send many requests before it reads a reply. A client sends each frame whole.

A reply's body starts with a status byte:

| Status | Name | Meaning | The connection |
| --- | --- | --- | --- |
| 0 | OK | The server did what the request asked. The request's section lists the fields that follow. | stays open |
| 1 | Refused | A transaction's condition failed, or another owner holds a lease. Nothing changed. | stays open |
| 2 | Malformed | The frame's body is another sequence of bytes than its operation's fields. | ends |
| 3 | Forbidden | The operation belongs to the other type of credential (see [Credentials](credentials.md)). | stays open |
| 4 | Authentication failed | The first frame's name and password differ from every credential that the server admits. | ends |
| 5 | Unsupported version | The first frame names another version. One byte follows, the server's version. | ends |
| 6 | Too large | The frame's length is over the cap for its place (see [Limits](limits.md)). The server sends this reply before the body arrives. | ends |
| 7 | Invalid | The request's fields are well formed and name something outside what the operation works on. The rest of the body is a sentence in UTF-8. Nothing changed. | stays open, except after a [first frame](#first-frame) |
| 8 | Failed | The store failed, and the server's log holds the error. A failed write is in the store or absent from it. | stays open |

After a reply whose row says that the connection ends, the server closes the connection, and the frames behind that one stay unanswered.

## First Frame

| Field | Content |
| --- | --- |
| 1 byte | the protocol version, 1 |
| bytes | the credential's name |
| bytes | the password |

The reply is the status alone, OK when the server logged the credential in.

On the port for jobs the reply is Invalid, with its sentence, while the server serves as many jobs as it admits, and the connection then ends (see [Jobs](server.md#jobs)).

## Keys and Versions

A key and a value are arbitrary bytes, and a key may be empty. Every key of a request is a key of the credential's project (see [Credentials](credentials.md)).

Every write that changes the store takes a sequence number of its own, and the numbers rise from 1 in the order of the writes. A key's version is the sequence number of the write that last put it, so two values of one key have two versions. A reply to a write carries the write's sequence number.

A request's body starts with the operation's byte. The sections below list the fields after it. A server answers Malformed to an operation that it does not define.

## Get, Operation 1

| Field | Content |
| --- | --- |
| bytes | the key |
| 1 byte | flags: 1 asks for the version without the value, 2 asks for the remaining time to live |
| 8 bytes | a version of the key whose value the client holds, or 0, which is below every key's version |

The OK reply holds 1 byte that is 1 when the project has the key and 0 otherwise. For a key that it has, the key's version follows in 8 bytes, then 1 byte that is 1 when a value follows, then the value as bytes. The value follows unless flag 1 is set or the key is at the request's version. With flag 2 the reply for a key that the project has ends with 8 bytes: 0 for a key without a time to live, and otherwise the remaining milliseconds plus 1.

## Multi-Get, Operation 2

| Field | Content |
| --- | --- |
| 4 bytes | the number of keys |
| bytes, repeated | each key |

The OK reply holds 1 byte that is 1 when the reply answers only the first keys of the request, then the number of keys that it answers in 4 bytes, then one answer for each of them in the request's order: 1 byte that is 1 for a key that the project has, and for such a key its version in 8 bytes and its value as bytes. The reply answers at least one key, and it stops at its byte cap (see [Limits](limits.md)). The client asks for the remaining keys in another request. One reply reads one state of the store.

## Scan, Operation 3

| Field | Content |
| --- | --- |
| bytes | the prefix |
| 1 byte | flags: 1 leaves the values out, 2 scans from the last key to the first, 4 resumes after the cursor |
| bytes | the cursor, a key, which is empty unless the flags hold 4 |
| 4 bytes | the limit, the most entries to return |

A scan covers the keys that start with the prefix, in the order of their bytes or, with flag 2, in the reverse order. With flag 4 it covers only the keys that come after the cursor in the scan's order.

The OK reply holds 1 byte that is 1 when the scan's range holds a key behind the reply's last entry, then the number of entries in 4 bytes, then each entry: the key as bytes, the version in 8 bytes, and, unless flag 1 is set, the value as bytes. A reply ends at the limit or at its byte cap (see [Limits](limits.md)), whichever comes first. To continue, the client sends the scan again with flag 4 and the reply's last key as the cursor. One reply reads one state of the store, and the next reply reads the state at its own request.

## Range Scan, Operation 9

| Field | Content |
| --- | --- |
| bytes | the start key |
| bytes | the end key, which is empty for a range without an upper bound |
| 1 byte | the flags, as in Scan |
| bytes | the cursor, as in Scan |
| 4 bytes | the limit, as in Scan |

A range scan covers the keys from the start key up to but not including the end key, in the order of their bytes or, with flag 2, in the reverse order. A start key above the end key covers no key, and the reply is OK. The start and end keys follow the range rule of the credential's project (see [Credentials](credentials.md)).

The OK reply holds the store's sequence number at the state that the reply reads in 8 bytes, and then the fields of a Scan reply.

## Count, Operation 4

| Field | Content |
| --- | --- |
| bytes | the prefix |
| 1 byte | the grouping: 0 for one count, 1 for groups by a delimiter, 2 for groups by a length |
| 4 bytes | the grouping's parameter: 0 for grouping 0, the delimiter's byte value for grouping 1, the length for grouping 2 |

With grouping 0 the OK reply holds the number of keys that start with the prefix, in 8 bytes. Otherwise it holds the number of groups in 4 bytes and then each group in key order: the group as bytes and its number of keys in 8 bytes. With grouping 1 a key's group is the key through the first delimiter byte after the prefix, or the whole key when the delimiter is absent after the prefix. With grouping 2 a key's group is its first bytes up to the length, or the whole of a shorter key. A count reads keys from the tree and from the changes in memory, and it takes the tree's subtree totals where it can.

## Put, Operation 5

| Field | Content |
| --- | --- |
| bytes | the key |
| bytes | the value |

The OK reply holds the key's new version in 8 bytes.

## Delete, Operation 6

| Field | Content |
| --- | --- |
| bytes | the key |

The OK reply holds the write's sequence number in 8 bytes. The reply is the same for a key that the project lacks.

## Transaction, Operation 7

| Field | Content |
| --- | --- |
| 4 bytes | the number of conditions |
| repeated | each condition: the key as bytes, 1 byte for its type, then 8 bytes that hold the version of a version condition, 0 for absence and for a value, and the sequence number of a range condition, then for the type 2 the end key as bytes and for the type 3 the value as bytes |
| 4 bytes | the number of effects |
| repeated | each effect: 1 byte for its type, the key as bytes, and the type's field |

A condition's type is 0 for a version, 1 for absence, 2 for a range, and 3 for a value. A condition for a version holds when the project has the key at that version, a condition for absence holds when the project lacks the key, and a condition for a value holds when the project has the key with exactly that value. [Operations](operations.md#writes) states what an absent key holds and how much a condition reads. A write earlier in the same commit counts, so a pipelined put followed by a transaction that conditions on its value sees the put. A condition for a range holds as [Operations](operations.md#conditions-on-a-range) states over the range that Range Scan defines. The sequence number comes from a reply that reads the range, such as the Range Scan reply. The effect types are:

| Type | Effect | Field after the key |
| --- | --- | --- |
| 0 | puts the key | the value as bytes |
| 1 | deletes the key | the effect ends at the key |
| 2 | adds to the counter under the key | the amount in 8 bytes, signed |
| 3 | puts the key with a time to live (TTL) | the value as bytes, and then the TTL in 8 bytes, from 1 to 3,153,600,000,000 milliseconds, which is 36,500 days |

A counter is a value that holds a signed 64-bit integer in decimal digits, and a key that the project lacks counts as 0. The server checks the conditions and applies the effects in order as one write, so every effect or none reaches the store, and each key that the transaction puts takes the write's sequence number as its version.

The server deletes a key at the end of its TTL (see [Expiry](server.md#expiry)). The TTL starts at the server's reading of its clock for the commit. An addition keeps the key's TTL, and every other put replaces or removes it. The delete takes a sequence number, so a condition for a range that held the key fails when its sequence number is lower than the delete's.

The OK reply holds the write's sequence number in 8 bytes, then the number of additions in 4 bytes, then the sum of each addition in the effects' order, each in 8 bytes, signed. A transaction without effects changes nothing, and the number in its reply is free for the next write. The reply is Refused when a condition fails, a range condition included. It is Invalid when an addition's key holds another value than a counter or the sum leaves the 64-bit range, when a range condition names a sequence number after the store's last commit, and when the transaction exceeds a cap on its conditions (see [Limits](limits.md)).

## Lease, Operation 8

| Field | Content |
| --- | --- |
| bytes | the key |
| bytes | the owner |
| 8 bytes | the duration in milliseconds, at most 31,536,000,000, which is 365 days |

The server gives the key's lease to the owner when the project lacks the key, the lease under it expired, or the owner already holds it. The lease then expires one duration after the server's reading of its clock for the write. The OK reply holds that expiry in 8 bytes, as nanoseconds since the Unix epoch. The Refused reply holds the present holder's expiry in the same form.

The server reads its clock once for all the writes that it commits together, so every lease of a commit counts from one instant. A client compares the expiries that the server returned with each other, and it leaves its own clock out of every comparison.

The key's value is the expiry in 8 bytes and then the owner, which a Get returns and a Put or a Delete replaces. The key and its value stay in the store after the lease expires. The reply is Invalid when the key holds a value of fewer than 8 bytes.

## Range Delete, Operation 10

| Field | Content |
| --- | --- |
| bytes | the start key |
| bytes | the end key, which is empty for a range without an upper bound |
| 4 bytes | the limit, the most keys to delete |

The server deletes the first keys of the range in the order of their bytes, up to the lower of the limit and the server's cap (see [Limits](limits.md)), in one write. The range is the one of Range Scan.

The OK reply holds the write's sequence number in 8 bytes, the number of deleted keys in 8 bytes, 1 byte that is 1 when the range holds more keys, and the last deleted key as bytes, which is meaningful when the number of deleted keys is above 0. A write that deletes no key changes nothing, as a transaction without effects does. To delete a longer range, the client sends the request again with the start key set to the last deleted key and a zero byte. A key put into the range after that key is deleted by a later request, and a key put before it stays.

## Sequence, Operation 11

The request holds no field after the operation's byte. The OK reply holds the sequence number of the last commit that the state it reads includes, in 8 bytes, which is 0 for a store without a commit. A client reads it before a count and conditions a later transaction on it (see [Transaction](#transaction-operation-7)).

## Put Returning Previous, Operation 12

The request holds the fields of Put. The write is the one that Put makes.

The OK reply starts with the key's new version in 8 bytes, as Put's does. Then 1 byte is 1 when the key held a value just before this write. For such a key, the previous value's version follows in 8 bytes, and then its bytes. "Just before" is in commit order, so a write earlier in the same commit counts. The reply is Invalid when the commit's returned previous values pass the limit of [Limits](limits.md).

## Delete Returning Previous, Operation 13

The request holds the fields of Delete. The write is the one that Delete makes, so a key that the project lacks still takes a sequence number and leaves a deleted key.

The OK reply holds the write's sequence number in 8 bytes, as Delete's does, then the previous value as Put Returning Previous states it.

## Hold Snapshot, Operation 14

The request holds no field after the operation's byte. The server keeps the state after its last commit for the connection, and the OK reply holds that state's sequence number in 8 bytes. Until the connection releases the snapshot, its Get, Multi-Get, Scan, Range Scan, Count, and Sequence requests answer from that state. Its writes go to the store as before, and its reads leave them out. A second Hold Snapshot replaces the first.

The server ends a snapshot at its age limit (see [Limits](limits.md)). Each of the connection's reads then gets the reply Invalid until the connection releases the snapshot or holds another. The reply to Hold Snapshot is Invalid when the server's connections already hold as many snapshots as it keeps.

## Release Snapshot, Operation 15

The request holds no field after the operation's byte, and the reply is the status alone. The connection's later reads answer from the server's present state. The reply is OK for a connection without a snapshot, and a connection's end releases its snapshot.

## Administrative Operations

The administrative credential alone may send these five, and they are all that it may send (see [Credentials](credentials.md)).

| Operation | Fields | OK reply |
| --- | --- | --- |
| 16, set a credential | the project's name as bytes, the password as bytes | the status alone |
| 17, delete a credential | the project's name as bytes | 1 byte that is 1 when the credential existed |
| 18, list the credentials | the body ends at the operation's byte | the number of names in 4 bytes, then each name as bytes, in order |
| 19, delete a project's keys | the project's name as bytes | the number of deleted keys in 8 bytes |
| 22, set a compression dictionary | the dictionary's number in 4 bytes, its bytes as bytes | the status alone |

The reply is Invalid when a name breaks the rule for names, and for operation 19 when the project has a credential. For operation 22 the reply is Invalid when the dictionary's number or size breaks the rules of [Dictionaries](format.md#dictionaries).

## Backup, Operation 20

`diskey backup -from` sends this operation (see [Credentials](credentials.md) and [Network Backup](backup.md#network-backup)). The request holds, after the operation's byte, the backup's ID as a byte string and an offset in 8 bytes. A new backup has an empty ID and the offset 0. The server answers with a run of reply frames, each with the status OK and then the part that it carries in 1 byte:

| Part | Name | The fields that follow |
| --- | --- | --- |
| 1 | ID | The backup's ID, to the end of the frame. A client keeps it as it is. |
| 2 | File | A file's type in 1 byte, its number in 8 bytes, and its size in 8 bytes. The types are 1, the tree, with the number 0, 2, a value file, and 3, a segment of the log. |
| 3 | Data | The next bytes of the backup, to the end of the frame. |

One ID reply comes first, then a File reply for each file of a [backup](backup.md#what-a-backup-is), then the Data replies. The backup's bytes are those of the files in the order of their replies, and the Data replies carry them from the request's offset. A Data reply can hold bytes of several files (see [Limits](limits.md)). The reply with the last byte ends the run. The client names the files from their types and numbers as [File Formats and Recovery](format.md) states.

A request with an ID and an offset resumes that backup on any connection, after a restart of the server too. The server answers it with the same ID and File replies, and with the bytes from the offset. It refuses the request once a checkpoint has followed the one that the backup holds, and the client then starts a new backup. Each request's ID and the store's files are all that the server needs to send a backup.

A reply with another status than OK ends the run in place of the rest of the backup. The status is Failed when the server cannot read its store, a damaged record included. It is Invalid, before any ID reply, when the backup cannot resume, when the offset is past its last byte, and when the server already sends as many backups as it can at once. The connection stays open after either.
