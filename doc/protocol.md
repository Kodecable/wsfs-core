# WSFS Protocol Specification

**Status:** draft. Not yet final.
**Wire version:** `WSFS/draft.8`

This document specifies the WebSocket Filesystem (WSFS) protocol: a path-based
remote file access protocol carried over WebSocket, intended for lightweight
but essentially complete remote mounts. It is the single normative document for
the protocol.

## 1. Overview

WSFS is a request/response protocol. A client opens one WebSocket connection,
authenticates during the HTTP handshake, and then sends commands. The server
answers each command with a response identified by the same client mark. WSFS
is path-based: the server exposes a storage tree of host paths, and the
protocol has no inode model of its own. Mount clients translate WSFS calls into
their native interface, and vice versa.

## 2. Transport and handshake

- The connection is a WebSocket connection (RFC 6455). Only binary messages
  are used.
- The client must request the `WSFS/draft.8` subprotocol in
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
  them; clients must not assume either outcome.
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

## 5. Partial responses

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
| `NLink` | `u32` | number of directory entries referring to the object, at least 1 |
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
`SETATTR_MODE` 0x4, `SETATTR_OWNER` 0x8, `SETATTR_ATIME` 0x10.

`XAttrFlag` (`u32`): `SETXATTR_NORMAL` 0, `SETXATTR_APPEND` 1,
`SETXATTR_CREATE` 2, `SETXATTR_REPLACE` 3, `XATTR_NOFOLLOW` 0x80000000.

`FileLockInfo`:

| Name | Type |
| --- | --- |
| `Type` | `u8` (`FILELOCK_UNLOCK` 0, `FILELOCK_READLOCK` 1, `FILELOCK_WRITELOCK` 2) |
| `Whence` | `u8` (`SeekFlag`) |
| `Start` | `u64` |
| `Size` | `u64` |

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
| `ErrorNotSupport` | 13 | `ENOTSUP` |
| `ErrorAccessRestricted` | 14 | `EACCES` / `EPERM` / `EROFS` |
| `ErrorTooLong` | 15 | `ENAMETOOLONG` |
| `ErrorStateBlocked` | 16 | blocked by server state |
| `ErrorSpecialFileBlocked` | 17 | special file type not served |
| `ErrorCrossDevice` | 18 | `EXDEV` |
| `ErrorNoXAttr` | 19 | `ENODATA` / `ENOATTR` |
| `ErrorRange` | 20 | `ERANGE` / `EOVERFLOW` |
| `ErrorOFDLockConflict` | 21 | `EAGAIN` from an open-file-description lock |

## 10. Commands

Each command definition lists the request payload and the success response
payload, in wire order. An error response replaces the success payload with a
human-readable string (section 4). "Empty" means no payload at all.

### CmdOpen (1)

Request: `Path path`, `OpenFlag oflag`, `u32 mode`
Response: `u32 fd`

### CmdClose (2)

Request: `u32 fd`
Response: empty

### CmdRead (3)

Request: `u32 fd`, `u64 size`
Response: `bytes data`

### CmdReadDir (4)

Request: `Path path`
Response: a sequence of `Dirent` records with no separators or markers. The
payload may be split over partial responses (section 5); the records are
concatenated across messages.

### CmdReadLink (5)

Request: `Path path`
Response: `string target`, relative to the storage root.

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
Response: empty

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
Response: `FileLockInfo lock`

### CmdSetFileLock (27)

Request: `u32 fd`, `FileLockInfo lock`
Response: empty

### CmdSetFileLockWait (28)

Request: `u32 fd`, `FileLockInfo lock`
Response: empty

### CmdLink (29)

Request: `Path target`, `Path new_path`
Response: empty

### CmdSetXAttr (30)

Request: `Path path`, `XAttrFlag flag`, `string key`, `bytes value`
Response: empty

### CmdGetXAttr (31)

Request: `Path path`, `string key`, `XAttrFlag flag`
Response: `bytes value`

### CmdListXAttr (32)

Request: `Path path`, `XAttrFlag flag`
Response: `bytes names`

### CmdRemoveXAttr (33)

Request: `Path path`, `string key`, `XAttrFlag flag`
Response: empty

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
| 3 | `READDIRPLUS_INDICATOR_PREFETCH_SKIP` | none |

- The first section (ROOT) lists the requested directory as `CONTINUE`
  records.
- A `PREFETCH` marker starts the prefetch section of the next directory entry
  from the ROOT result, in ROOT order. The entries of that directory follow as
  `CONTINUE` records.
- `PREFETCH_SKIP` abandons the current prefetch section and starts the next
  one. It follows the same ordering rule.
- An empty directory is a `PREFETCH` marker immediately followed by the next
  marker.
- Prefetch sections are optional. A client must accept a response that only
  contains the ROOT section, and must not require prefetches for correctness.
- A `Dirent` whose mode is not a directory is never the start of a prefetch
  section.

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
