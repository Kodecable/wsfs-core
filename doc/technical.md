# Technical

[toc]

## Server

### WebDAV

This server's WebDAV implementation aims for broad client compatibility and best-effort standards compliance in common file operations. It does not aim to implement the WebDAV specification in full.

This server advertises WebDAV Class 1 and supports a limited set of properties (`resourcetype`, `getcontenttype`, `getcontentlength`, `getetag`, `displayname`, and `getlastmodified`). It ignores property changes requested by `PROPPATCH` and does not support dead properties, `LOCK`, or `UNLOCK`.

This server supports the `PATCH` method for [sabre/dav partial update](https://sabre.io/dav/http-patch/), as well as Apache `mod_dav`-style partial `PUT` with a `Content-Range` header. In both partial write modes, the range header determines the write start offset. The server intentionally does not enforce a match between Content-Length and the specified range length.

#### ETag and Conditional Request

This server provides **weak validation only**. Treat entity tags as opaque values. File responses to `GET`, `HEAD`, `PUT`, and `PATCH` include an `ETag`. The `getetag` property in `PROPFIND` uses the same value. Directories have no ETag. By default WSFS omits the `W/` prefix for compatibility with WebDAV clients. Set `EmitETagWeakPrefix = true` in `[Webdav]` to emit it.

WSFS ignores the `W/` prefix when comparing entity tags in `If-Match`, `If-None-Match`, and WebDAV `If`. This deliberately relaxes the HTTP strong comparison requirement for `If-Match`. For downloads, `If-Range` retains the standard strong comparison rule. WSFS always treats locks as unlocked in WebDAV `if`.

#### Download Query

For `GET` and `HEAD` requests, the `download` query parameter controls the `Content-Disposition` response header. When the parameter is present, the response is sent as an attachment unless its value is `false` or `0`:

- `/path/to/file` return a response without `Content-Disposition`.
- `/path/to/file?download` and `/path/to/file?download=1` return an attachment.
- `/path/to/file?download=false` and `/path/to/file?download=0` return an inline response.

#### Root Quota Properties

A `PROPFIND` request for the storage root includes `quota-available-bytes` and `quota-used-bytes` when the underlying filesystem provides capacity information. These values describe the underlying filesystem; they are not an enforced WSFS quota. The properties are reported on the root only.

#### Test

This server passed all tests in [litmus](http://www.webdav.org/neon/litmus/) 0.13 `basic` and `copymove`:

```
-> running `basic':
 0. init.................. pass
 1. begin................. pass
 2. options............... WARNING: server does not claim Class 2 compliance
    ...................... pass (with 1 warning)
 3. put_get............... pass
 4. put_get_utf8_segment.. pass
 5. put_no_parent......... pass
 6. mkcol_over_plain...... pass
 7. delete................ pass
 8. delete_null........... pass
 9. delete_fragment....... pass
10. mkcol................. pass
11. mkcol_again........... pass
12. delete_coll........... pass
13. mkcol_no_parent....... pass
14. mkcol_with_body....... pass
15. finish................ pass
<- summary for `basic': of 16 tests run: 16 passed, 0 failed. 100.0%
-> 1 warning was issued.
-> running `copymove':
 0. init.................. pass
 1. begin................. pass
 2. copy_init............. pass
 3. copy_simple........... pass
 4. copy_overwrite........ pass
 5. copy_nodestcoll....... pass
 6. copy_cleanup.......... pass
 7. copy_coll............. pass
 8. copy_shallow.......... pass
 9. move.................. pass
10. move_coll............. pass
11. move_cleanup.......... pass
12. finish................ pass
<- summary for `copymove': of 13 tests run: 13 passed, 0 failed. 100.0%
```

### Reload

Servers that support reload will handle the POSIX signal `SIGHUP` and reload their configuration.

The reload operation is thread-safe. If the new configuration has errors, the server will refuse to reload and continue using the old configuration.

Reloading keeps established WSFS sessions and lets in-flight requests finish. TLS settings are re-read even when the certificate paths are unchanged.

`Network` and `Address` are compared as written, and a changed target is bound while the old socket is still open, so a change that actually listens on the same socket (e.g. `":8080"` to `"0.0.0.0:8080"`) fails with `address already in use`; if you really need the different spelling, restart instead.

On Linux, `systemd_socket` takes one descriptor whose `Address` is empty or the unit's `FileDescriptorName`, and only at process start: a reload can switch to `tcp`/`unix` but not into activation or to another descriptor.

For a filesystem Unix socket, if an existing socket file is at the path (not a symlink or other file type), WSFS-Core removes it without probing whether it is active and rebinds; non-socket paths are never removed. Ensure only a single instance uses a given socket path, as starting another will replace the existing socket file. Socket files WSFS-Core created are removed on a best-effort basis at shutdown.

### WebUI

The WebUI is designed for modern browsers. Its HTML is also designed for browsing with text-based browsers such as w3m and Lynx. It requires no cookies. JavaScript is optional. Without it, you can still browse directories and download files, but cannot perform uploads or other interactive operations.

### Reverse Proxy

This server will automatically detect the `Host` header (in fact, most code avoids using the host/base-url). You only need to forward connections to it, and it should handle them perfectly.

By default, the server uses the direct connection address as the client address. If you run behind a reverse proxy and need the upstream client IP in logs or something, set `RealIpHeader` in server config. When `RealIpHeader` is set, the server uses the first element in that header as the remote address.

```toml
RealIpHeader = "X-Forwarded-For"
# Common choices are `X-Forwarded-For` or `X-Real-IP`, depending on your proxy setup.
```

#### Proxy Auth

When `[ProxyAuth].Enable` is set to `true`, WSFS-Core delegates authentication and user attribute resolution to a trusted upstream reverse proxy instead of using HTTP Basic authentication.

- `[ProxyAuth]` is mutually exclusive with `[Anonymous].Enable`, `[[Storages]]`, and `[[Users]]`; configuring them together fails server startup/reload.
- Only expose WSFS-Core to the trusted reverse proxy (for example via a Unix socket or loopback address), and ensure the proxy strips any client-supplied `X-Wsfs-User-*` headers before setting its own.
- Every request must carry all four headers (each appearing exactly once):
  - `X-Wsfs-User-Name`: non-empty username without ASCII control characters.
  - `X-Wsfs-User-Path`: absolute host path to the user's storage root, without `..` segments or NUL bytes. When `[ProxyAuth].PercentEncodedPath` is `true`, the value is percent-decoded (path-style, preserving literal `+`).
  - `X-Wsfs-User-ReadOnly`: boolean, parsed with Go's [`strconv.ParseBool`](https://pkg.go.dev/strconv#ParseBool).
  - `X-Wsfs-User-MaxSessions`: unsigned 32-bit decimal integer (`0` means unlimited).
- Missing required headers are rejected with `401 Unauthorized` (without `WWW-Authenticate: Basic`). Duplicated or malformed headers are rejected with `400 Bad Request`.
- Resuming an existing WSFS session (`X-Wsfs-Resume`) checks `X-Wsfs-User-Name` and continues using the storage bound when the session was created.

### Symlinks

WSFS-Core does not harden its sandbox with chroot, jails or namespaces: it runs with the permissions of the user that starts it, and enforces the storage boundary itself (the rules below). Harden that user through the host's own user system, or put the process in a chroot, jail or container yourself if you need more.

A cheap first step is the service unit itself: run the server as a dedicated user and let systemd restrict the paths it can reach, for example `User=wsfs`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateTmp=yes`, `ReadWritePaths=/srv/wsfs` and `InaccessiblePaths=` for paths that must stay out of reach. An outside-pointing symlink can then only reach what the unit grants, without a chroot or container.

- A symlink that resolves inside its storage is served as a symlink: the protocol reports the target relative to the storage root, and the mount clients rewrite it under their mount point.
- A symlink that resolves outside its storage is an intentional administrator setup and is usable like any other path, including through WebDAV and the WebUI; reads and writes through it follow the server's permissions.
- A symlink created through WSFS cannot name a host path. Its target is either absolute, which is interpreted relative to the storage root, or relative, which is resolved against the directory that holds the link. Neither form may contain `.` or `..` components, so a created symlink can never leave the storage; leaving it requires an outside-pointing symlink the administrator already created. A relative target is stored as written, so moving the link keeps the target relative to the link's new directory.
- An outside-pointing symlink is not exposed as a symlink: `readlink` fails, and the entry is reported as the file or directory it resolves to, so host paths are not revealed to clients.
- `lstat` on a symlink can update the link's access time. The server reads the link on every getattr to decide whether it points outside the storage and must be flattened, and the kernel updates the link's atime when a symlink is read (subject to the mount's atime policy, for example `relatime`). POSIX does not require `lstat` to change the metadata it reports, so this is a known difference.

### WSFS

#### Hard Links

Hard-link creation (`CmdLink`) is implemented only on the server side; mount clients do not create hard links, though they do pass through the backend link count (`st_nlink`) reported by the server.

WSFS does not use an inode model, and hard links are a poor fit because the server may span multiple filesystems while the client sees only a single WSFS filesystem. Symbolic links are recommended instead.

#### XAttr Filtering

WSFS natively supports Linux-style extended attributes (xattrs), but the server filters xattr operations by key prefix. By default, no prefixes are allowed, so all xattrs are blocked. Blocked xattrs are omitted from list results, and operations targeting blocked keys are rejected.

#### Session Limits

Session limits are unsigned 32-bit integers. WSFS session counts can be bounded globally via `WSFS.MaxSessions` and per user via `WSFS.DefaultUserMaxSessions`, with optional per-user overrides via `Users[].MaxSessions` and `Anonymous.MaxSessions` (`0` means unlimited).

- Active sessions, hibernated sessions, and sessions undergoing destruction all count toward the global and per-user limits.
- When a limit is reached, new session handshakes are rejected with HTTP status `429 Too Many Requests`.
- Resuming an existing session (`X-Wsfs-Resume`) does not create a new session and is not blocked by the limits.
- Lowering limits on reload does not close existing sessions; it only prevents creating new sessions until counts drop below the new limits.

Once destruction starts, the session can no longer be resumed. The server stops retrying pending lock requests even if another process still holds a conflicting lock. Other operations, including filesystem I/O, can still delay cleanup. The session counts against both limits until all commands finish and cleanup completes.

The server logs `Destroying session` when cleanup starts and `Session destroyed` when it finishes. If cleanup is still pending after 120 seconds, the server logs a single warning for that session. The warning does not cancel the request or free the session slot.

## Client

### Mount

#### Linux

##### Direct Mount

In Linux, including Android, this client supports two ways to mount the file system:
- Using the `mount` syscall. (`--direct-mount`)
- Using the userspace tools `fusemount3` / `fusemount` (the default)

The direct-mount method requires root privileges but does not require userspace FUSE tools. It can be useful on Android, where those tools may be unavailable.

##### FUSE Connection ID

On Linux, when the mount uses the default userspace `fusemount` method, the mount client tries to read and log the FUSE connection ID from `/proc/self/mountinfo`. This value also can be found as the Dev field in the Stat_t result for a file in the mount. If the ID cannot be determined, the client logs a warning instead.

The connection ID can be used to abort a FUSE connection when a mount is stuck and cannot be unmounted normally (e.g. `wsfs mount` killed by SIGKILL). Replace `<id>` and `<mountpoint>` with the values from the mount log:

```shell
$ echo 1 > /sys/fs/fuse/connections/<id>/abort'
$ fusermount3 -uz <mountpoint>
```

Aborting a connection is an emergency recovery procedure. In-flight FUSE requests will fail, so use it only after a normal unmount cannot complete.

##### Record Locks

The mount forwards record locks (`fcntl` with `F_SETLK`, `F_SETLKW`, `F_GETLK` and the `F_OFD_*` variants) to the server, which owns the lock state. POSIX and OFD locks share the `POSIX_OFD` lock domain:

- The mount sends absolute byte offsets. The server uses `SEEK_SET` for every record lock operation, so file growth cannot move the start of a pending lock.
- The mount passes the kernel's owner token unchanged. POSIX locks therefore follow per-process ownership, while OFD locks follow the open file description, exactly as on a local filesystem.
- The server groups locks by `(domain, owner)` and keeps one kernel description per `(file, owner)`. A lock of an owner replaces the overlapping part of its previous locks and never conflicts with them; different owners conflict. A process that reaches the same file through several descriptors still merges its own locks, because they all resolve to the same owner.
- Closing any descriptor releases the record locks of the closing process on that file: `FLUSH` carries the owner token of the closing process, and the mount sends an unlock over the whole file for that owner. OFD locks belong to the descriptor and are released when the mount sees `RELEASE`: it records which owners it sent on each descriptor and unlocks them before closing it.
- `F_GETLK` is answered in the record domain and ignores the locks of the querying owner. The mount reports `l_pid` only when the returned conflict matches exactly one owner it still has recorded; otherwise the conflict came from elsewhere and the PID is reported as 0.
- `F_SETLKW` blocks on the server. The result arrives through the reliable response channel, so a connection loss does not lose the result of a lock that was granted while the connection was down.
- Deadlock detection (`EDEADLK`) is not provided: the kernel does not detect it for OFD or flock locks either. Record locks are never emulated locally; where the server cannot use the kernel's lock calls (non-Linux), requests report `ENOTSUP`.

##### BSD Flock

`flock(2)` uses its own `FLOCK` lock domain, separate from record locks, matching Linux where the two lock lists never interact:

- A flock conflicts with other flocks and never with a record lock, even inside the same mount.
- The server applies the lock with the kernel's `flock(2)` on the client's descriptor, so the lock follows the descriptor and is released when it is closed. The protocol carries whole-file flocks only; a partial range is rejected.
- There are no handling modes any more: flock is always forwarded to the server in the `FLOCK` domain. The old `--flock` mount option is still accepted for compatibility and is ignored.

##### Linux FUSE Lock Mapping

The protocol never sees a lock family. It compares the pair `(Domain, Owner)`
for equality and nothing else, so the family semantics are carried entirely by
the values the client puts into those fields and by when the client releases
them. This section describes how Linux FUSE delivers the three families and how
they interact, so that clients map them consistently.

###### How the kernel delivers them

| Family | Entry points | FUSE command | `Domain` | `Owner` | Range |
| --- | --- | --- | --- | --- | --- |
| POSIX | `F_SETLK`, `F_SETLKW`, `F_GETLK` | `CmdSetFileLock`, `CmdSetFileLockWait`, `CmdGetFileLock` | `LOCK_DOMAIN_POSIX_OFD` | the process (`current->files`), scrambled | as requested |
| OFD | `F_OFD_SETLK`, `F_OFD_SETLKW`, `F_OFD_GETLK` | same commands | `LOCK_DOMAIN_POSIX_OFD` | the open file description (`struct file`), scrambled | as requested |
| flock | `flock(2)` with `LOCK_SH`, `LOCK_EX`, `LOCK_UN` | `CmdSetFileLock`, with the FUSE `FUSE_LK_FLOCK` marker | `LOCK_DOMAIN_FLOCK` | the open file description, scrambled | the whole file |

- No field distinguishes POSIX from OFD: the request has no OFD flag, and the
  `pid` of a lock request is the caller's thread group for every request whose
  type is not unlock, OFD included. Inside the POSIX_OFD domain the owner token
  is the only distinction, and the client passes it through unchanged.
- POSIX and OFD owner tokens come from different objects and never compare
  equal, even when the lock request uses the same file descriptor.
- `flock` is delivered as an ordinary set-lock request with the FLOCK marker,
  with the descriptor as owner and a range that covers the whole file.

###### Conflicts

POSIX and OFD locks share one domain and behave exactly as on a local Linux
filesystem: one owner replaces and merges with itself, different owners conflict
when their ranges overlap and at least one side is a write lock. `flock` is a
domain of its own and therefore never interacts with record locks, which is also
the behaviour of a local Linux filesystem.

| Holder \ Requester | POSIX | OFD | flock |
| --- | --- | --- | --- |
| POSIX | same process: replace/merge; different processes: conflict | conflict, even in one process and even on one descriptor | none: different domain |
| OFD | conflict, even in one process and even on one descriptor | same descriptor: replace/merge; different descriptors: conflict, even in one process | none: different domain |
| flock | none: different domain | none: different domain | same descriptor: replace; different descriptors: conflict |

###### Lifetime

- **POSIX.** Closing any descriptor releases every POSIX lock the process holds
  on that file. The kernel reports the closing process in `FLUSH`, so the client
  releases the process owner in the POSIX_OFD domain (`FILELOCK_UNLOCK`, whole
  file) when it sees that `FLUSH`. Locks are not inherited across `fork`: the
  child has its own process owner and its own descriptors.
- **OFD.** Locks belong to the open file description. They survive `dup` and
  `fork`, and are released when the last reference to the description is closed.
  The kernel reports no owner for them on `RELEASE`, so the client releases the
  description owner in the POSIX_OFD domain when the description is released.
- **flock.** Same lifetime as the description. `LOCK_UN` on any duplicate
  unlocks the whole description. `RELEASE` may carry the FLOCK-unlock marker and
  the description token, which lets the client release the flock owner in the
  FLOCK domain directly.

###### Queries

- `F_GETLK` is delivered with the *process* as owner in the POSIX_OFD domain. It
  ignores that process's POSIX locks, sees OFD locks of the same domain, and does
  not see `flock` locks, which live in another domain. This matches a local Linux
  filesystem.
- `F_OFD_GETLK` is delivered with the *description* as owner in the POSIX_OFD
  domain. It ignores that description's locks and sees other descriptions and
  POSIX locks.
- Linux reports `l_pid` of `-1` for OFD locks. The client cannot distinguish
  families, so it reports the recorded caller pid for local owners and `0` for
  unknown owners (see the `FileLockInfo` rules in the protocol).

###### flock is a separate domain

`flock` uses `LOCK_DOMAIN_FLOCK`, so it never conflicts with record locks and a
partial record-lock unlock cannot split a whole-file flock. `flock` locks on
different descriptions still conflict with each other, and because every client
uses the same domain value for `flock`, flock conflicts are visible across
clients as well. This is the local Linux behaviour; no derived owner token is
needed.

###### Blocking

`F_SETLKW` and blocking `flock` requests first try the kernel lock immediately.
Only a conflict queues a retry. Both lock domains share the session's
queue. A further conflict returns `EBUSY` while the queue
is full. Unlocks and requests that succeed immediately bypass this limit.

Each session keeps the settings in effect when it was created, even after
reload or resume. In the server's `[WSFS]` section, zero selects the default.

| Setting | Default | Meaning |
| --- | ---: | --- |
| `LockWaitLimit` | 64 | Maximum pending waits per session (0 uses the default) |
| `LockSlowThresholdMs` | 1000 | Scheduled retry delays in milliseconds before a request joins the slow group |
| `LockSlowIntervalMs` | 1000 | Interval between slow scans in milliseconds (minimum 64) |

One worker per session retries new waiters after 1 ms, doubling the delay
up to 64 ms. A new waiter restarts this backoff for the fast group only.
Each request accumulates its own scheduled delays. The worker checks slow
requests together at the configured interval. A newer request may acquire
the lock first.
Retries continue during hibernation and stop at permanent session destruction.
Pending record lock requests keep a reference to their owner's open file
description across retries, including across whole-file unlocks. The protocol
leaves the outcome of a concurrent close unspecified. This server returns
`EBADF` if a retry finds the requested descriptor closed.

Frequent lock conflicts with external processes or other mounts can reduce
throughput because polling may miss the moment a lock becomes available.
In an informal comparison, there are roughly 20% drop is an estimate.

**TODO:** Benchmark contended `F_SETLKW` and blocking `flock` directly.
Consider offering kernel blocking as an alternative if it is acceptable for
user that unable to cancel the request in session destruction.

##### XAttr Filtering

The mount client applies an independent xattr filter. The client and server filters are independent, so a key must pass both filters. See the Server section above for more information about server-side xattr filtering.

For xattr values that do not fit in one WSFS command, the client splits a write into an initial set operation followed by append operations by default. This can expose an intermediate or partially updated value, so atomic all-or-nothing behavior cannot be guaranteed for oversized xattr writes.

Disable XAttr Append when an oversized xattr write must fail instead of being split. In that mode, the client returns `ERANGE` before sending the write. This prevents the client's append sequence but does not change the atomicity guarantees of the underlying filesystem for other xattr operations.

#### Caching

The Linux mount uses the kernel's FUSE caches and a matching in-memory cache of its own:

- File data goes through the kernel page cache. The mount does not set `FOPEN_KEEP_CACHE`, so the cached pages are dropped every time a file is opened; within one open, repeated reads are served from memory. Writes are forwarded to the server and update the cached pages.
- Attribute, entry, and negative lookups are cached for `--struct-timeout` seconds (60 by default). On a directory-cache hit the mount returns the remaining lifetime to the kernel, so the kernel usually answers a revalidation without contacting the mount.
- The mount also caches directory listings for the same interval, so a lookup of a name in a cached listing is answered without contacting the server, including a negative result.
- Each user-space cache miss registers its own snapshot before the RPC. Concurrent misses issue independent requests. Only the last registered fill can populate the cache, regardless of reply order. A failed fill leaves the cache empty if it still owns the slot. The timeout starts at registration, and prefetched children inherit the original directory snapshot's deadline.
- Local mutations invalidate affected snapshots, including the parent listing that carries the child's attributes. An in-flight fill cannot reinstall an invalidated snapshot. This matters because a stale size returned by a later lookup can make the kernel report an early end of file. Nothing invalidates the caches when another mount or a local process changes the backend, so such changes become visible only after the interval expires or the file is reopened. Workloads that must compare against the backend read it directly rather than through a second mount.

`--no-cache` (Linux only) disables both layers: it conflicts with `--struct-timeout`, uses a zero struct timeout and opens files with `FOPEN_DIRECT_IO`, so reads and writes bypass the page cache and every operation reaches the server. It is a consistency-first mode and correspondingly slower: each read and write becomes a round trip, with no readahead and no reuse across opens. `mmap` still uses the page cache; the mount advertises `FUSE_DIRECT_IO_ALLOW_MMAP` when the kernel offers it so shared mappings keep working, and kernels without that capability reject shared `mmap` of a direct-IO file with `ENODEV`.

#### Unix Mode Bits

The Unix mount client preserves the setuid, setgid, and sticky bits when translating file modes between the local mount interface and WSFS. The backend filesystem's normal permission rules still apply.

## Protocol

The complete wire format is specified in [protocol.md](protocol.md).

### Timestamps and Object Identity

The protocol carries four timestamps; the specification defines the wire layout. The values are opaque pass-through data read from the backend: WSFS does not define when access or modification times are updated. Mount clients report the transmitted values; when the backend cannot provide one, clients fall back to `mtime`. Linux servers read the timestamps through `statx` in one call, so birth time is reported whenever the kernel and the backend filesystem support it; other backends report what their native stat structure exposes.

When the backend exposes an inode number, the server combines it with the device number and runs the pair through a fixed 64-bit finalizer to produce `InoHash`, which is transmitted with every file entry. A fixed function is used deliberately: the identity must not change when the server restarts, and it must not reveal the raw inode numbers. Mount clients use `InoHash` as their object identity, so a file keeps the same identity when it is renamed, which keeps the kernel's dentry valid across revalidation lookups. Servers without such an identity send `0`; clients then derive a mount-local identity from the path. The server also transmits the backend link count, so hard links created outside WSFS are visible to clients.

The mount clients forward explicit timestamp changes to the server. Reads that hit the client's memory cache do not update atime; only reads that reach the server let the backend filesystem update it according to its own mount policy. This keeps cached reads cheap, and modern systems care little about atime.

On Linux 32-bit systems, the server uses time64-compatible system calls where necessary to avoid the Y2038 limitation. The protocol can carry timestamps beyond 2038, subject to the capabilities of the backend filesystem and operating system.

### Ownership and Identity

WSFS and this implementation neither transmit nor map user or group ids; they only distinguish whether an object belongs to the user and group the session runs as. Mount clients therefore operate with, and see, the server's runtime identity. This is deliberate: it keeps deployment and the implementation simple, and it is portable across platforms.

The conversion and recognition rules are documented with the server and client. See the Symlinks section for the security considerations.

A chown is sent as that relation. By default a chown that changes the user or the group to an id other than the session's own is silently replaced with the session's id for the fields it changes: this keeps an extraction that restores a foreign owner (for example `nobody:nogroup`) from leaving files the session cannot access or change. `--allow-other-owner` passes such requests through instead.

### Request Scheduling and Splitting

For read, write, and `copy_file_range` operations, the client does not necessarily send exactly one WSFS request for each kernel operation. The server does not necessarily translate each WSFS request into exactly one syscall either; it may split or combine work as needed. The server does not guarantee the order in which concurrent syscalls start or complete, but it sends a response only after the syscall or syscalls associated with that response have completed. Other operations, such as `open` and `renameat`, preserve their operation-specific atomicity and request semantics.

Large reads will read data in segments on the server, large writes use the internal write-stream mechanism, and large `copy_file_range` calls are split into smaller requests. A single `copy_file_range` request is limited to 32 MiB; the client automatically splits larger operations.

For read, write, and `copy_file_range`, callers must rely on returned byte counts and errors, and must not assume a one-to-one mapping between kernel requests and protocol messages or completion events.

### Append writes

WSFS-Core has not yet unified append semantics across platforms. Ordinary
appends to a regular file work as expected when the mount client and server
run on the same platform, all access to the file goes through one mount,
and the application keeps the append mode it selected at open time.

#### Mount clients

All mount clients use `CmdWriteAt` with the offset supplied by the local
filesystem layer. Large writes use a write stream starting at that offset.
The clients forward `O_APPEND` in `CmdOpen` when the mount layer supplies it.
They do not switch to `CmdWrite` for appends or propagate later changes made
with `fcntl(F_SETFL)` to the server.

| Mount platform | How an append reaches WSFS |
| --- | --- |
| Linux | FUSE normally passes `O_APPEND` at open and calculates the write offset from the local inode size. |
| FreeBSD | FUSE omits `O_APPEND` from the open flags because it shares handles by access mode. The kernel sets the offset to the file size for an append. |
| OpenBSD | FUSE can pass `O_APPEND` on the first open and reuse that handle for later opens with the same access mode. It queries the file size to position an append. |
| macOS | The client forwards the flags and offset supplied by macFUSE. Whether macFUSE passes `O_APPEND` at open has not been verified. |
| Windows | WinFsp normally resolves an end-of-file write to a byte offset. Its FUSE adapter supplies a writable access mode without setting `O_APPEND` for cgofuse. |

#### Servers

The table describes writable regular files opened on the server **with**
`O_APPEND`. Without that flag, `CmdWrite` uses the current file position and
`CmdWriteAt` uses the requested offset. Each write-stream chunk follows the
same positioning rules as `CmdWriteAt`.

| Server platform | `CmdWrite` | `CmdWriteAt` |
| --- | --- | --- |
| Linux | `write` appends at EOF. | `pwrite` appends at EOF, ignoring the offset. |
| FreeBSD 15.1 | `write` appends at EOF. | The VFS applies append mode to `pwrite` too. |
| OpenBSD | `write` appends at EOF. | `pwrite` uses the requested offset. |
| macOS | `write` appends at EOF. | XNU clears append mode for `pwrite`, which uses the requested offset. |
| Windows | `File.Write` normally appends through an append-only handle. | The same handle normally forces `File.WriteAt` to append even with an explicit offset. |

On Windows, opening with both `O_TRUNC` and `O_APPEND` retains ordinary write
access for truncation. After truncation, the handle no longer enforces
append-only writes. `CmdWrite` can use the current position and `CmdWriteAt`
can use the supplied offset.

#### Limits and follow-up

Independent mounts can choose the same end offset before either write
reaches the server. If the server honors that offset, one write can overwrite
the other. Conversely, an OpenBSD mount can reuse an append handle for a
positioned write, causing a Linux server to append data that should have
overwritten an existing range. WSFS-Core does not guarantee atomic append
across mounts or across all chunks of a large write.

- **TODO (implementation)** Preserve append intent across platforms without
  redirecting positioned writes when handles are shared or flags change.
  Test mixed-platform clients and servers and concurrent appends from
  independent mounts.
- **TODO (protocol)** Specify how `O_APPEND` interacts with `CmdWrite`,
  `CmdWriteAt` and write streams, including which side selects EOF and what
  atomicity callers can rely on.

### Session Resume

After the initial WSFS WebSocket handshake, the server returns a session identifier in the `X-Wsfs-Resume` header.

After a connection loss, the server keeps the session in a hibernated state. The mount client sends the `X-Wsfs-Resume` header on a new WebSocket handshake to resume the existing session. A normal WebSocket close initiated by the mount client starts [session destruction](#session-limits).

### WebSocket Keepalive

The mount client sends WebSocket ping frames at a configurable interval. Set it to `0` to disable client keepalive. A ping that does not complete within 10 seconds is treated as a connection failure and triggers session recovery.
