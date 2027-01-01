# Locks

A lock is a key that a client puts with a time to live (TTL), so the server frees the lock of a client that stopped. Each step is one [Transaction](protocol.md#transaction-operation-7). The value is a token, 16 random bytes that the client makes anew for each acquisition, and `milliseconds` is the TTL.

| Step | Condition | Effect |
| --- | --- | --- |
| Acquire | `Absent(lock)` | `PutWithTTL(lock, token, milliseconds)` |
| Renew | `AtValue(lock, token)` | `PutWithTTL(lock, token, milliseconds)` |
| Write under the lock | `AtValue(lock, token)` | the writes that the lock protects |
| Release | `AtValue(lock, token)` | `Delete(lock)` |

With the [Python client](python-client.md), a client that holds a lock for one write runs this:

```python
token = os.urandom(16)
if client.transaction([diskey.Absent(b"lock")], [diskey.PutWithTTL(b"lock", token, 30_000)]) is not None:
    held = [diskey.AtValue(b"lock", token)]
    client.transaction(held, [diskey.Put(b"report", b"done")])
    client.transaction(held, [diskey.Delete(b"lock")])
```

A refused write under the lock means that the lock expired or has another holder. A renewal keeps the token, so it leaves the condition of a write valid. `remaining_ttl` tells a client that found the lock held how long the present TTL still runs.

The sequence number in the reply to Acquire rises with each acquisition. A system outside Diskey can use the number to fence off an earlier holder, by refusing a request whose number is below the highest one that it has seen.

## Lost Replies

A client whose connection ended before a reply cannot tell whether the step took effect. It connects again and, with the same token, does what the table states for the step.

| Step | After a lost reply |
| --- | --- |
| Acquire | The client sends Acquire, and after a refusal Renew. It holds the lock when either one is applied. |
| Renew | The client sends Renew. A refusal means that it lost the lock. |
| Release | The client sends Release. A refusal means that the lock is free or has another holder. |
| Write under the lock | The client reads what the write would have changed. |

An Acquire that was under way when its connection ended can still take effect after the client gave up. The lock then stays held until its TTL ends.

## Clocks

The TTL runs on the server's clock (see [Expiry](server.md#expiry)). A client that measures its TTL on its own monotonic clock, from the moment at which it sends Acquire or Renew, reaches the end no later than the server does, as long as the two clocks run at the same rate.
