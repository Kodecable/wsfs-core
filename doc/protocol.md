# WSFS Protocol Specification

**Status:** draft. Not yet final.
**Wire version:** `WSFS.draft.12`

This document specifies the WebSocket Filesystem (WSFS) protocol: a path-based
remote file access protocol carried over WebSocket, intended for lightweight
but essentially complete remote mounts. It is the single normative document for
the protocol.

## 1. Overview

WSFS is a request/response protocol. A client opens one WebSocket connection,
authenticates during the HTTP handshake, and then sends commands. The server
answers each command with a response identified by the same client mark, or,
for commands whose outcome must survive a reconnect, through the reliable
response channel (section 5.2). WSFS is path-based: the server exposes a
storage tree of host paths, and the protocol has no inode model of its own.
Mount clients translate WSFS calls into their native interface, and vice versa.

## 2. Transport and handshake

- The connection is a WebSocket connection (RFC 6455). Only binary messages
  are used.
- The client must request the `WSFS.draft.12` subprotocol in
  `Sec-WebSocket-Protocol`; the server must select it. The subprotocol is the
  only version negotiation. Versions are not compatible: a peer that does not
  see its own version must refuse the connection.
- Authentication uses the `Basic` scheme of the `Authorization` header during
  the HTTP handshake. If the client does not provide credentials and the server
  does not allow anonymous access, or the credentials are wrong, the handshake
  fails with HTTP status 401.
- The `X-Wsfs-Resume` request and response headers are described in section 3.

## 3. Session resume

Resuming a session is optional for the server.

`X-Wsfs-Resume` is part of the protocol: every WSFS server must recognize it.
A request that carries it is a request to resume the named session, and a
response may carry the identifier of a newly created session. A server must not
ignore the header.

- A fresh handshake, one without an `X-Wsfs-Resume` request header, creates a
  new session. A server that supports resuming returns the session identifier
  in the `X-Wsfs-Resume` response header. The identifier is an opaque ASCII
  string of at most 128 characters; clients must send it back verbatim.
- A client that wants to resume sends that identifier in the `X-Wsfs-Resume`
  request header of a new handshake.
- A server that does not support resuming must refuse a resume request with an
  error status, but must not use HTTP status 412 for that. It must not silently
  create a new session in place of the requested one.
- A server that supports resuming must refuse a resume request as follows:
  - HTTP status 400 if the named session does not exist, the authenticated
    client has no access to it, or it cannot be resumed at all.
  - HTTP status 412 if the session exists and the client has access to it, but
    it is temporarily unavailable, for example because another connection
    currently holds it.
- **Restored on resume:** the session association with the authenticated user
  and storage, the open file descriptors (`FD` values remain valid), and the
  open-file-description locks associated with them.
- **Not restored:** requests that were in flight when the previous connection
  was lost. They may have been executed or not, and the protocol does not retry
  them; clients must not assume either outcome. This applies to commands with a
  direct response. Reliable-response commands (section 5.2.5) behave
  differently:
  - the server appends `ErrorAccepted` before executing the command and appends
    the result when the command finishes, also while the session is hibernating;
  - when a connection is lost, before the session counts as hibernated (and can
    be resumed), the server must ensure that every reliable-response request
    received on that connection has its `ErrorAccepted` entry appended to the
    ring buffer, and that no further requests from the lost connection will be
    accepted or executed; it does not wait for commands that are still
    executing;
  - the channel, its entries and its cursor survive the reconnect;
  - on resume the client continues with `CmdGetReliableResponse`; a request
    without an `ErrorAccepted` entry was not received and may be sent again.
- A session that ended because the client closed the connection normally
  cannot be resumed. A hibernating session is kept only for the server's
  implementation-defined timeout.

## 4. Message framing

Every message has this layout:

```
request:  [clientMark: u8] [cmd: u8] [payload...]
response: [clientMark: u8] [code: u8] [payload...]
```

- `clientMark` is chosen and defined by the client. The server does not
  interpret it, except for the commands explicitly documented as client-mark
  aware. For every other command the server has no understanding of
  `clientMark` at all and may process requests with the same `clientMark`
  concurrently. A client-mark aware command may compare marks for equality and
  impose additional restrictions on how that command uses the mark, but no
  mark is reserved globally; see the definition of each command.
- `code` is an `ErrorCode` (section 9).
- The request payload and the payload of a response are defined by the command
  (section 10). A response whose code is neither `ErrorOK` nor
  `ErrorPartialResponse` is an error response; its payload is a human-readable
  string, which clients must not interpret.
- Commands are executed concurrently and responses may arrive in any order.
- Strings are encoded as `u16 length` followed by UTF-8 bytes (at most 65535
  bytes). Byte arrays are always the last field of a message and carry no
  length prefix: they extend to the end of the message.
- All integers are little-endian.

## 5. Responses

### 5.1 Partial responses

- A response whose code is `ErrorPartialResponse` means that another message
  with the same `clientMark` follows and is part of the same response. The
  final message of a response is either `ErrorOK` or an error code.
- The maximum message size is 32768 bytes. A response that does not fit is
  split into several messages, each starting with the same `clientMark` and
  `ErrorPartialResponse`.
- A request must fit into one message. Clients split requests themselves, for
  example by splitting `CmdCopyFileRange` calls.
- A client must treat the payloads of all messages of one response as one
  logical payload. In responses defined as a sequence of records, each record
  is contained entirely in one message and is never split across messages.

### 5.2 Reliable response channel

A response identified by `clientMark` is unobservable once the connection that
carried it is gone: the client cannot tell whether the command was executed.
The reliable response channel is a second delivery path for commands whose
outcome must survive a reconnect.

#### 5.2.1 Entries

The server keeps a ring buffer of entries per session. An entry is:

| Field | Type | Meaning |
| --- | --- | --- |
| `Seq` | `u32` | sequence number |
| `Len` | `u16` | length of `Body` |
| `Body` | `[clientMark: u8][code: u8][payload...]` | same layout as a response message |

- `Seq` numbers entries within one session and wraps at `2^32`. All comparisons
  use serial arithmetic: `seq_before(a, b)` is `(int32)(a - b) < 0`. The number
  of buffered entries is always smaller than `2^31`.
- The ring buffer belongs to the session: it survives a lost connection and is
  discarded when the session ends.
- Entries are appended in completion order. `next` is the sequence number the
  next appended entry will get; every buffered entry has a sequence number
  before `next`.

#### 5.2.2 Cursor

The server keeps one cursor: the sequence number of the first entry the client
has not consumed yet. The channel returns entries starting at that cursor.

#### 5.2.3 Reading entries

`CmdGetReliableResponse` (section 10) returns zero or more complete entries,
possibly fewer than are buffered. An empty payload means that no entry follows
the cursor at that moment. There is no "more" flag: a client that wants to know
when more data is available waits for a notification (section 5.2.4).

The response is a regular response and may be split with `ErrorPartialResponse`
as in section 5.1; an entry is never split across messages.

`CmdAdvanceReliableCursor` (section 10) sets the cursor to a valid position:

- `target == cursor` is a no-op;
- a `target` that is not after `cursor` in serial arithmetic is rejected with
  `ErrorInvalid`; a move that wraps around `2^32` is after `cursor` and is
  valid;
- a `target` that is after `next` in serial arithmetic is rejected with
  `ErrorInvalid`;
- otherwise the cursor becomes `target`.

The command reports only a status code. It is idempotent: sending the same
`target` again is a no-op once the cursor has reached it.

#### 5.2.4 Notification

The server announces that a channel has entries with a response frame whose code
is `ErrorNotifyPush`. The `clientMark` of that frame is a channel number, not a
request mark; currently only channel `0`, the reliable response channel, is
defined. The payload is empty. A notification belongs to no command that happens
to use the same mark, and a client distinguishes it by the code. Notifications
are hints and may be lost.

#### 5.2.5 Reliable-response commands

A command is a reliable-response command when its definition says so. Such a
command produces no direct response. The server appends instead:

1. an entry carrying `ErrorAccepted` for that mark, as soon as the message is
   received and before the command is executed. A well-framed message with an
   invalid payload also gets this entry, followed by the final entry with an
   error code;
2. one or more entries carrying the final response: `ErrorPartialResponse`
   entries while the payload continues, then the final `ErrorOK` or error code.

The client learns that a request was received because its `ErrorAccepted` entry
exists. Because the server appends `ErrorAccepted` for every received request
before the session becomes hibernated and resumable (section 3), a client that
resumes and consumes the channel up to `next` without seeing `ErrorAccepted`
for a request knows the request was never received and may send it again.
Entries are identified by `Seq`, so entries that are delivered again after a
lost cursor advance are recognizable.

#### 5.2.6 Sizes

A response body is limited to `32768 - 2` bytes (`clientMark` + `code`). An entry
body is `[clientMark][code][payload]`, so the payload of an entry is limited to
`32768 - 2` (outer header) `- 4` (`Seq`) `- 2` (`Len`) `- 2` (inner header)
bytes. The rules of section 5.1 apply unchanged otherwise.

#### 5.2.7 Capacity

The capacity of the ring buffer is implementation-defined. Appending an entry
must not block indefinitely; a server that cannot buffer an entry may terminate
the session.

## 6. Value encoding

| Name | Encoding |
| --- | --- |
| `u8`, `u32`, `u64` | unsigned integer |
| `i64` | signed two's complement integer |
| `string` | `u16` byte length + UTF-8 bytes |
| `bytes` | the rest of the message |
| `Timespec` | `i64 seconds` + `i64 nanoseconds` |
| `Path` | `string`, absolute, begins with `/`, must not contain `.` or `..` segments |
| `FD` | `u32`, opaque to the client, `0` is never valid |
| `ClientMark` | `u8` |

## 7. FileInfo

`FileInfo` describes one filesystem object:

| Name | Type | Meaning |
| --- | --- | --- |
| `Size` | `u64` | size in bytes |
| `Mode` | `u32` | `FileMode` (section 8.1) |
| `Flags` | `FileInfoFlags` | owner relation and timestamp validity (section 8.2) |
| `NLink` | `u32` | number of directory entries referring to the object (`0` if unlinked while still open) |
| `InoHash` | `u64` | server-provided identity hint |
| `MTime` | `Timespec` | last modification time, always meaningful |
| `ATime` | `Timespec` | last access time, meaningful when `TIME_ATIME` is set |
| `CTime` | `Timespec` | last status change time, meaningful when `TIME_CTIME` is set |
| `BTime` | `Timespec` | creation (birth) time, meaningful when `TIME_BTIME` is set |

Timestamps are opaque values read from the backend filesystem. WSFS does not
define when they are updated; the backend decides and the values are
transmitted as-is. `MTime` is always meaningful; for the other timestamps a
clear flag means unknown, not the epoch. Reading a file is not required to
update `ATime`: servers may leave access time updates to the backend or skip
them altogether.

`InoHash` is a server-provided identity hint. It must not be `0` for a file
that the client is expected to access normally. Its value is opaque: clients
must not interpret it, and it may change if the object is deleted and
recreated.

## 8. Shared types

### 8.1 FileMode

`FileMode` is a `u32` bitmask:

| Name | Value |
| --- | --- |
| `MODE_TYPE_DIR` | `0x80000000` |
| `MODE_TYPE_APPEND` | `0x40000000` |
| `MODE_TYPE_EXCLUSIVE` | `0x20000000` |
| `MODE_TYPE_TEMPORARY` | `0x10000000` |
| `MODE_TYPE_SYMLINK` | `0x08000000` |
| `MODE_TYPE_DEVICE` | `0x04000000` |
| `MODE_TYPE_NAMEDPIPE` | `0x02000000` |
| `MODE_TYPE_SOCKET` | `0x01000000` |
| `MODE_TYPE_SETUID` | `0x00800000` |
| `MODE_TYPE_SETGID` | `0x00400000` |
| `MODE_TYPE_CHAR_DEVICE` | `0x00200000` |
| `MODE_TYPE_STICKY` | `0x00100000` |
| `MODE_TYPE_IRREGULAR` | `0x00080000` |
| `MODE_TYPE` | `0x8f280000` |
| `MODE_PERM` | `0o00000777` |

### 8.2 FileInfoFlags

`FileInfoFlags` is a `u8`. It combines the owner relation in its low two bits
with timestamp validity above them. Reserved bits must be `0`.

| Name | Value | Meaning |
| --- | --- | --- |
| `OWNER_MASK` | `0x03` | mask of the owner relation |
| `OWNER_NN` | 0 | user is neither the owner nor in the owner group |
| `OWNER_UN` | 1 | user is the owner |
| `OWNER_NG` | 2 | user is in the owner group |
| `OWNER_UG` | 3 | both |
| `TIME_ATIME` | `0x10` | `ATime` is meaningful |
| `TIME_BTIME` | `0x20` | `BTime` is meaningful |
| `TIME_CTIME` | `0x40` | `CTime` is meaningful |

### 8.3 Other flags and enums

`OpenFlag` (`u32`): `O_RDONLY` 0, `O_WRONLY` 1, `O_RDWR` 2, `O_ACCMODE` 3,
`O_TRUNC` 0x200, `O_EXCL` 0x80, `O_CREAT` 0x40, `O_DIRECTORY` 0x10000,
`O_APPEND` 0x400, `O_SYNC` 0x101000, `O_DSYNC` 0x1000, `O_NOFOLLOW` 0x20000,
`O_NOATIME` 0x40000, `O_DIRECT` 0x4000.

`SeekFlag` (`u8`): `WHENCE_SET` 0, `WHENCE_CUR` 1, `WHENCE_END` 2,
`WHENCE_DATA` 3, `WHENCE_HOLE` 4.

`AllocateFlag` (`u32`): `FALLOC_FL_FALLOCATE` 0x00, `FALLOC_FL_KEEP_SIZE` 0x01,
`FALLOC_FL_PUNCH_HOLE` 0x02, `FALLOC_FL_COLLAPSE_RANGE` 0x08,
`FALLOC_FL_ZERO_RANGE` 0x10, `FALLOC_FL_INSERT_RANGE` 0x20,
`FALLOC_FL_UNSHARE_RANGE` 0x40.

`RenameFlag` (`u32`): `RENAME_NOREPLACE` 0x1, `RENAME_EXCHANGE` 0x2,
`RENAME_WHITEOUT` 0x4.

`SetAttrFlag` (`u8`, bit mask): `SETATTR_SIZE` 0x1, `SETATTR_MTIME` 0x2,
`SETATTR_MODE` 0x4, `SETATTR_OWNER` 0x8, `SETATTR_ATIME` 0x10,
`SETATTR_NOFOLLOW` 0x20.

`XAttrFlag` (`u32`): `SETXATTR_NORMAL` 0, `SETXATTR_APPEND` 1,
`SETXATTR_CREATE` 2, `SETXATTR_REPLACE` 3, `XATTR_NOFOLLOW` 0x80000000.

`FileLockInfo`:

| Name | Type | Meaning |
| --- | --- | --- |
| `Type` | `u8` (`FILELOCK_UNLOCK` 0, `FILELOCK_READLOCK` 1, `FILELOCK_WRITELOCK` 2) | Lock type |
| `Start` | `u64` | Absolute byte offset from the beginning of the file |
| `Size` | `u64` | Range length in bytes. Zero extends through EOF, including future growth. |
| `Owner` | `u64` | lock owner, chosen by the client; opaque to the server |
| `Domain` | `u8` | lock domain: `LOCK_DOMAIN_POSIX_OFD` 0, `LOCK_DOMAIN_FLOCK` 1 |

In the `POSIX_OFD` domain, `Start` and `Size` may each be zero independently.
In the `FLOCK` domain, both `Start` and `Size` must be zero.

Locks are keyed by the pair `(Domain, Owner)`:

- Locks with the same pair replace and merge with each other. Locks with
  different owners in the same domain conflict according to their types. Locks
  in different domains never conflict, even when their owners compare equal.
- `CmdGetFileLock` ignores locks with the same pair as the request and reports
  only conflicts from the request's domain.
- `FILELOCK_UNLOCK` removes locks of the request's pair in the requested range.
  `Start` 0 with `Size` 0 removes every lock of that pair on the file.
- The server does not interpret `Owner` or `Domain`; it compares both for
  equality. Their values are meaningful within one session.
- The `Owner` of a `CmdGetFileLock` result is 0; its `Domain` is the domain of
  the request.

### 8.4 Dirent

| Name | Type | Meaning |
| --- | --- | --- |
| `Name` | `string` | entry name, no `/` |
| `FI` | `FileInfo` | metadata of the entry |

## 9. Errors

The response code is one of:

| Name | Value | Corresponds to |
| --- | --- | --- |
| `ErrorOK` | 0 | success |
| `ErrorPartialResponse` | 1 | response continues in another message |
| `ErrorUnknown` | 2 | unspecified failure |
| `ErrorBusy` | 3 | `EBUSY` |
| `ErrorExists` | 4 | `EEXIST` |
| `ErrorNotExists` | 5 | `ENOENT` |
| `ErrorLoop` | 6 | `ELOOP` |
| `ErrorNoSpace` | 7 | `EDQUOT` / `ENOSPC` |
| `ErrorNotEmpty` | 8 | `ENOTEMPTY` |
| `ErrorInvalid` | 9 | `EINVAL` |
| `ErrorInvalidFD` | 10 | `EBADF` / `EBADFD` |
| `ErrorType` | 11 | `ENOTDIR` |
| `ErrorIO` | 12 | `EIO` |
| `ErrorNotSupport` | 13 | `ENOTSUP` / `ENOSYS` |
| `ErrorAccessRestricted` | 14 | `EACCES` / `EPERM` / `EROFS` |
| `ErrorTooLong` | 15 | `ENAMETOOLONG` |
| `ErrorStateBlocked` | 16 | blocked by server state |
| `ErrorSpecialFileBlocked` | 17 | special file type not served |
| `ErrorCrossDevice` | 18 | `EXDEV` |
| `ErrorNoXAttr` | 19 | `ENODATA` / `ENOATTR` |
| `ErrorRange` | 20 | `ERANGE` / `EOVERFLOW` |
| `ErrorLockConflict` | 21 | `EAGAIN` from a lock held by another owner |
| `ErrorAccepted` | 22 | the command was received; the final response follows in a later entry |
| `ErrorNotifyPush` | 23 | server push on a channel (section 5.2.4); never a command response |
| `ErrorFileTooBig` | 24 | `EFBIG` |

`ErrorAccepted` is not final, like `ErrorPartialResponse`, but means "accepted,
not executed yet". Cursor violations use `ErrorInvalid`; no new code is added
for them.

## 10. Commands

Each command definition lists the request payload and the success response
payload, in wire order. An error response replaces the success payload with a
human-readable string (section 4). "Empty" means no payload at all.

### CmdOpen (1)

Request: `Path path`, `OpenFlag oflag`, `u32 mode`
Response: `u32 fd`

For files opened with `O_DIRECT`, the client is responsible for aligning
file offsets and I/O lengths as required by the backing filesystem.

### CmdClose (2)

Request: `u32 fd`
Response: empty

### CmdRead (3)

Request: `u32 fd`, `u64 size`
Response: `bytes data`

For both `CmdRead` and `CmdReadAt`, the server must make a best effort to
read `size` bytes. A successful response may contain fewer bytes only at
EOF. If a read fails, the server must return an error even if it has
already sent partial responses. The client must discard those partial
responses on error.

### CmdReadDir (4)

Request: `Path path`
Response: a sequence of `Dirent` records with no separators or markers. The
payload may be split over partial responses (section 5.1); the records are
concatenated across messages.

### CmdReadLink (5)

Request: `Path path`
Response: `string target`, relative to the storage root. The returned target
must fit in one response frame after the two-byte header and two-byte string
length prefix, or the server returns `ErrorTooLong`.

### CmdWrite (6)

Request: `u32 fd`, `bytes data`
Response: `u64 written`

### CmdSeek (7)

Request: `u32 fd`, `SeekFlag whence`, `i64 offset`
Response: `u64 offset`

### CmdAllocate (8)

Request: `u32 fd`, `AllocateFlag flag`, `u64 offset`, `u64 size`
Response: empty

### CmdGetAttr (9)

Request: `Path path`
Response: `FileInfo fi`

### CmdSetAttr (10)

Request: `Path path`, `SetAttrFlag flag`, `FileInfo fi`
Only the `FileInfo` fields selected by `flag` are meaningful: `Size`,
`Mode`, `MTime`, `ATime` and the owner relation. A timestamp that is not
selected is left unchanged.

With `SETATTR_NOFOLLOW` the change applies to the symbolic link itself instead
of its target. The client sets it when the kernel hands it a link inode, which
only happens for `lchown` and `utimensat` with `AT_SYMLINK_NOFOLLOW`. The
combination with `SETATTR_SIZE` or `SETATTR_MODE` is rejected where the
platform cannot change a link's size or mode.
Response: empty

### CmdSync (11)

Request: `u32 fd`
Response: empty

### CmdMkdir (12)

Request: `Path path`, `u32 mode`
Response: empty

### CmdSymLink (13)

Request: `string target`, `Path path`
Response: empty

### CmdRemove (14)

Request: `Path path`
Response: empty

### CmdRmDir (15)

Request: `Path path`
Response: empty

### CmdFsStat (16)

Request: `Path path`
Response: `u64 total`, `u64 free`, `u64 available`

### CmdReadAt (17)

Request: `u32 fd`, `u64 offset`, `u64 size`
Response: `bytes data`

### CmdWriteAt (18)

Request: `u32 fd`, `u64 offset`, `bytes data`
Response: `u64 written`

### CmdCopyFileRange (19)

Request: `u32 src_fd`, `u32 dst_fd`, `u64 src_offset`, `u64 dst_offset`, `u64 size`
Response: `u64 copied`

### CmdRename (20)

Request: `Path old_path`, `Path new_path`, `RenameFlag flag`

Reliable-response command (section 5.2.5). Final payload: empty.

### CmdSetAttrByFD (21)

Request: `u32 fd`, `SetAttrFlag flag`, `FileInfo fi`
Only the `FileInfo` fields selected by `flag` are meaningful: `Size`,
`Mode`, `MTime`, `ATime` and the owner relation. A timestamp that is not
selected is left unchanged.
Response: empty

### CmdReadDirPlus (22)

Request: `Path path`
Response: directory entries and prefetches, see section 12.

### CmdWriteStreamOpen (23)

Request: `u32 fd`, `u64 offset`, `bytes data`
Client-mark aware. See section 11.
Response: the stream result (section 11).

### CmdWriteStreamData (24)

Request: `u8 is_end`, `bytes data`
Client-mark aware. See section 11.
Response: the stream result (section 11).

### CmdCloneFileRange (25)

Request: `u32 src_fd`, `u32 dst_fd`, `u64 src_offset`, `u64 dst_offset`, `u64 size`
Response: empty

### CmdGetFileLock (26)

Request: `u32 fd`, `FileLockInfo lock`

Reliable-response command (section 5.2.5). Final payload: `FileLockInfo lock`,
the conflicting lock.

### CmdSetFileLock (27)

Request: `u32 fd`, `FileLockInfo lock`

Reliable-response command (section 5.2.5). Final payload: empty.

### CmdSetFileLockWait (28)

Request: `u32 fd`, `FileLockInfo lock`

Reliable-response command (section 5.2.5). Blocks on the server; it may still be
blocked when the connection is lost, and its result is appended to the channel
when it completes. The server may limit the number of pending lock waits.
If a request would exceed that limit, it completes with `ErrorBusy`.
If `CmdClose` closes the same descriptor while the request is pending,
the outcome of `CmdSetFileLockWait` is unspecified.
Final payload: empty.

### CmdLink (29)

Request: `Path target`, `Path new_path`
Response: empty

### CmdSetXAttr (30)

Request: `Path path`, `XAttrFlag flag`, `string key`, `bytes value`

Reliable-response command (section 5.2.5). Final payload: empty.

### CmdGetXAttr (31)

Request: `Path path`, `string key`, `XAttrFlag flag`
Response: `bytes value`

### CmdListXAttr (32)

Request: `Path path`, `XAttrFlag flag`
Response: `bytes names`

### CmdRemoveXAttr (33)

Request: `Path path`, `string key`, `XAttrFlag flag`
Response: empty

### CmdGetReliableResponse (34)

Request: empty
Response: `bytes entries`, zero or more complete entries (section 5.2.1)

### CmdAdvanceReliableCursor (35)

Request: `u32 target`
Response: empty

### CmdGetAttrByFD (36)

Request: `u32 fd`
Response: `FileInfo fi`

Returns the metadata of an open file descriptor. Unlike `CmdGetAttr` it does
not resolve a path, so it keeps working after the last directory entry of the
file was removed. A descriptor never names a symbolic link, because the
protocol has no way to open one, so there is no link to flatten.

## 11. Write streams

Large writes are sent as a stream of messages that share one `clientMark`.
`CmdWriteStreamOpen` and `CmdWriteStreamData` are client-mark aware: for these
two commands the server interprets the mark as a stream identifier and keeps
one stream per mark. That interpretation is confined to these commands. Other
commands, including other client-mark aware commands, may use the same mark at
the same time and give it their own meaning; the server does not reserve marks
globally.

- `CmdWriteStreamOpen` starts a stream at `offset` and carries the first chunk
  of data. It is not acknowledged.
- `CmdWriteStreamData` appends a chunk. A successful chunk that does not set
  `is_end` is not acknowledged either: the server sends no response for it.
- The writes of one stream are executed in the order in which the messages
  arrived on the WebSocket connection. Chunks are written one after another,
  each starting where the previous one ended, and the messages of one stream
  are never executed concurrently.
- The message that sets `is_end` closes the stream. The server then sends the
  final response: `ErrorOK` with `u64 written`, the total number of bytes
  written by the whole stream.
- If writing a chunk fails, the server sends one error response carrying the
  stream's `clientMark` and discards the remaining data of the stream. The
  final response is still sent when the `is_end` message arrives.
- Opening another stream with a mark that already has one open is an error
  (`ErrorInvalid`); this check applies only to the write-stream commands.
  `CmdWriteStreamData` for a mark without an open stream is an error
  (`ErrorInvalid`).

## 12. CmdReadDirPlus

`CmdReadDirPlus` streams the directory in sections. The payload of each message
is a sequence of records: an indicator byte followed by the record body.

| Indicator | Name | Body |
| --- | --- | --- |
| 1 | `READDIRPLUS_INDICATOR_CONTINUE` | one `Dirent` |
| 2 | `READDIRPLUS_INDICATOR_PREFETCH` | none |
| 3 | `READDIRPLUS_INDICATOR_PREFETCH_ABORT` | none |

The ROOT section lists the requested directory as `CONTINUE` records. The
first `PREFETCH` or `PREFETCH_ABORT` ends ROOT. A response may contain only
ROOT. Section boundaries are independent of frame boundaries.

- `PREFETCH` commits any active section and starts the next directory in
  ROOT order, skipping non-directory entries. `CONTINUE` adds a child.
- `PREFETCH_ABORT` discards the active section without consuming another
  directory. Ignore subsequent `CONTINUE` records and repeated aborts until
  the next `PREFETCH` or the end of the response.
- A final `ErrorOK` commits any active section. A committed section with no
  entries represents an empty directory. Aborted and unvisited directories
  remain uncached. An interrupted response discards the active section.

Prefetch is optional. A failed prefetch does not invalidate ROOT or any
previously committed section. The server can continue with another
`PREFETCH` and ends a successful ROOT listing with `ErrorOK`.

## 13. Scheduling and splitting

- The protocol does not promise a one-to-one mapping between kernel
  operations and messages. The server may split or combine work; for example it
  reads large files in segments and splits `copy_file_range` internally. A
  response is sent only after the work it covers has completed.
- `CmdCopyFileRange` requests are limited to 32 MiB of copied data per request.
  Clients must split larger requests.
- Commands are executed concurrently, except for the write-stream ordering
  guarantee of section 11. `open`, `rename` and similar operations keep their
  operation-specific atomicity.

## 14. Keepalive

WebSocket ping frames keep an otherwise idle connection alive. A client should
send them at a configurable interval (sending them at all is optional, but
recommended). A peer that does not receive a pong within its timeout treats the
connection as failed and recovers the session as described in section 3.

## 15. Versioning

The protocol version is the WebSocket subprotocol string. Any incompatible
change increments the draft number and is a hard break: peers that do not agree
on the version must refuse to connect. There is no negotiation of optional
features and no backward compatibility between drafts.

## Appendix: changes in draft.8

- `FileInfo` now carries `ATime`, `CTime`, `BTime` and `FileInfoFlags`.
  Previously only `MTime` was transmitted.
- `FileInfo` now carries `NLink` and `InoHash`.
- `Owner` and the timestamp flags are merged into `FileInfoFlags`.
- `Dirent` now nests a full `FileInfo` instead of repeating its fields.
- `CmdSetAttr` and `CmdSetAttrByFD` can select `ATime` with `SETATTR_ATIME`;
  an unselected timestamp is left unchanged.
- The subprotocol string changed from `WSFS/draft.7` to `WSFS/draft.8`.

## Appendix: changes in draft.9

- New reliable response channel: a per-session ring buffer of `Seq`-numbered
  entries with a server-side cursor and a push notification.
- New commands `CmdGetReliableResponse` (34) and `CmdAdvanceReliableCursor` (35).
- New codes `ErrorAccepted` (22) and `ErrorNotifyPush` (23); `ErrorLockConflict`
  (21) replaces the previous lock-conflict code and covers every lock domain.
- `FileLockInfo` gains `Owner` and `Domain`; locks are grouped by the pair.
- The three lock commands deliver their results through the reliable response
  channel and no longer answer directly.
- `CmdRename` and `CmdSetXAttr` deliver their results through the reliable
  response channel.
- The subprotocol string changed from `WSFS/draft.8` to `WSFS/draft.9`.

## Appendix: changes in draft.10

- New command `CmdGetAttrByFD` (36): metadata of an open file descriptor,
  which also works after the last directory entry was removed.
- `CmdSetAttr` gains `SETATTR_NOFOLLOW` (0x20): apply the change to the
  symbolic link itself instead of its target. `SETATTR_SIZE` and
  `SETATTR_MODE` combined with it are rejected where the platform cannot
  change a link's size or mode.
- The subprotocol string changed from `WSFS/draft.9` to `WSFS/draft.10`.

## Appendix: changes in draft.11

- New code `ErrorFileTooBig` (24) for `EFBIG`: an operation that exceeds the
  maximum file size no longer collapses into `ErrorUnknown` (`EIO`).
- The subprotocol string changed from `WSFS/draft.10` to `WSFS/draft.11`.

## Appendix: changes in draft.12

- `CmdReadDirPlus` indicator 3 now aborts a prefetch without advancing to
  another directory. A separate `PREFETCH` starts the next directory.
- `FileLockInfo` no longer carries `Whence`. All record lock offsets are
  absolute. This changes both lock requests and the `CmdGetFileLock` result.
- The subprotocol string changed from `WSFS/draft.11` to `WSFS.draft.12`.
