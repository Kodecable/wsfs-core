# Mount Blackbox Tests

These tests exercise the real WSFS mount path end to end:

1. Start a local WSFS server or connect to an existing endpoint.
2. Start `wsfs mount`.
3. Operate through the mounted filesystem.
4. Verify mount-visible results and, for a harness-managed server, backend state.

The suite catches regressions in protocol handling, FUSE nodes, caching, and
platform-specific mount code. This suite has already exposed several real business logic regressions. It does not replace unit tests.

## Requirements

All modes require a built `wsfs` binary. The runner looks for
`../../build/output/wsfs-linux-amd64`, then `../../build/output/wsfs`, then `wsfs` in `PATH`.
Use either `WSFS_BIN` or `--wsfs-bin` to override that selection for a different
build artifact. They are mutually exclusive and each sets the default for both
the server and the client.

Use `--server-bin` for `wsfs serve` and `--client-bin` for `wsfs mount`. Each
overrides the default for its role regardless of flag order. This applies to
cases and workloads. Cases using `--endpoint` only use the client binary.

Linux requires FUSE access for the current user. Windows requires WinFsp and
permission to create a drive-letter mount.

Advanced Linux tests additionally require `mkfs.btrfs`, `mount` loop support,
and permission to mount filesystems. The runner does not probe these
requirements. It runs the requested commands and reports their actual errors.

## Usage

Run the default self-contained suite:

```bash
go run .
```

List all cases. Cases marked `[advanced]` require `--advanced`:

```bash
go run . --list
```

Run one or more named cases:

```bash
go run . create_write_read_small sticky_bit_roundtrip
```

Cases that touch file data or metadata are registered in three cache modes, so
the suite covers the mount's cache configuration, not just its default:

| Suffix | Mount options | Metadata cache | Page cache |
| --- | --- | --- | --- |
| none | `--struct-timeout 0` | off | on, dropped on every open |
| `_cached` | mount defaults | 60 seconds | on, dropped on every open |
| `_no_cache` | `--no-cache` (Linux only) | off | off (direct IO) |

For example `go run . rename_file_cross_dir rename_file_cross_dir_cached
rename_file_cross_dir_no_cache`. The `_no_cache` variants are registered on
Linux only. Lock cases are independent of caching and are registered once.

Use `--work-root` to place local logs and retained artifacts elsewhere:

```bash
go run . --work-root /var/tmp/wsfs-blackbox
```

Run against an explicitly selected binary:

```bash
go run . --wsfs-bin ../../build/output/wsfs-linux-amd64
```

Test a new client against an older server:

```bash
go run . --server-bin /build/old/wsfs --client-bin /build/new/wsfs create_write_read_small
```

To use the default build for one side, omit its flag. For example,
`go run . --server-bin /build/old/wsfs` uses the default client.

### Existing Endpoint

Use `--endpoint` to exercise only the mount client against an existing server.
The runner does not start `serve` and cannot inspect server-side storage in
this mode. It therefore performs mount-visible verification only.

`--endpoint-work-root` is the relative directory under the endpoint mount that
the runner may reset and use for the case. Never point it at data that is not
reserved for this test. If omitted, the runner creates an isolated generated
directory below `.wsfs-blackbox`.

```bash
go run . \
  --endpoint wsfs://127.0.0.1:20001/ \
  --endpoint-work-root wsfs-blackbox
```

The endpoint work root is removed after a successful case. It is retained on
failure and when `--keep-work` is set.

### Advanced Linux Cases

`--advanced` adds Linux-only xattr, `copy_file_range`, `renameat2`,
`fallocate`, and OFD lock cases. It creates one new Btrfs image below the local
work root, formats it, mounts it with `-o loop`, and uses separate directories
inside that mount as the self-hosted server storage for all cases.

Only the mount, ownership adjustment, and unmount commands are elevated. The
format command, server, mount client, and cases continue as the invoking user.
The default escalation executable is `sudo`; its stdin, stdout, and stderr are
connected directly to the terminal so normal authentication works. Use
`--sudo` to provide a compatible wrapper path:

```bash
go run . --advanced
go run . --advanced --sudo /opt/local/bin/wsfs-test-sudo
```

When already running as root, the runner invokes the privileged commands
directly and does not run the configured escalation executable.

Advanced mode cannot be used with `--endpoint`: an external endpoint cannot
prove that its server storage is the runner-created Btrfs filesystem.

## Work Artifacts

The default local work root is `../../run/mount-blackbox/`. A retained case
contains its mount location and logs; self-hosted cases also contain their
generated server configuration. In advanced mode, the Btrfs image and its
unmounted data are retained below the local work root on failure or with
`--keep-work`; the runner reports that directory when advanced setup or a case
fails.

Successful local case directories are removed by default. `--keep-work` keeps
them for debugging. Failed cases are always retained.

## Covered Semantics

The default suite covers create, overwrite, append, truncation, offset I/O,
large I/O, directory visibility, rename/remove behavior, symlinks, cache
invalidation, session recovery, graceful close, and special mode bits.

Advanced Linux coverage adds:

- xattr set/create/replace/get/list/remove;
- `copy_file_range` with non-zero source and destination offsets;
- `RENAME_NOREPLACE` and `RENAME_EXCHANGE`;
- hole punching through `fallocate` while preserving file size;
- OFD lock conflict detection, query, release, and reacquisition.

Run this suite after changes to mount behavior, protocol handling, caching, or
the associated filesystem operation paths.

## Workloads

Workloads are longer scenarios with more freedom than cases: several client
mounts of one server, external tools, and durations measured in minutes. They
are opt-in and never run as part of the case suite.

```bash
go run . --list
go run . --workload sqlite_contend --workload-sqlite-duration 30s
go run . --workload lua_build_test --workload-resource-lua-src /path/to/lua-res
go run . --workload pjdfstest --workload-resource-pjdfstest /path/to/pjdfstest
go run . --workload git_repo
```

| Workload | Mounts | Requirements | What it checks |
| --- | --- | --- | --- |
| `sqlite_contend` | 2 | Linux, cgo | Three long-lived SQLite clients, two on one mount and one on the other, update one database for `--workload-sqlite-duration` (default 30s). The mounts use `--no-cache`, so each client reads the other's committed pages from the server and the workload exercises the locks rather than the cache. Every transaction uses the rollback journal (WAL is rejected), which must be created, synced and deleted through the mount. The database counter, the sum of the per-client believed counters and the row count must all equal the transactions the clients reported, `PRAGMA integrity_check` must be `ok`, and no journal may be left behind. Requires a cgo build (`CGO_ENABLED=1`). |
| `lua_build_test` | 1 | `gcc`, `make`, `ar` | Copies a prepared Lua 5.4 source and official test tree into a mount, builds it there, then runs `./lua -e "_U=true" all.lua` and requires `final OK`. |
| `git_repo` | 1 | `git` | Creates 2000 files of 4 KiB in eight directories at two levels inside a mount, commits them, clones the repository inside the same mount, and requires `git fsck --strict`, a clean `git status`, empty diffs and the same file count and sizes in the clone. |
| `pjdfstest` | 1 | Linux, ext4 backing store, `prove`, `perl`, `openssl` | Runs the unprivileged functional subset of the pjdfstest POSIX system call suite through the mount. Test files that chown or run the helper with `-u`/`-g` need root and are skipped. The backing store must be ext4: the suite only sees `FUSE.WSFS`, so its filesystem-specific logic cannot detect the server's filesystem. A non-ext4 backing store fails the workload before any test runs; `--workload-pjdfstest-allow-non-ext4` runs it anyway without adjusting any expectation. Failing files under `mknod`/`mkfifo` (the protocol has no mknod command) and `link` (hard links are disabled on the test server) are expected, as are files elsewhere that exercise mknod/mkfifo/bind or hard links as part of a broader test, and the path-length tests whose name reaches the host PATH_MAX once the server prepends its storage prefix; any other failure fails the workload. |

The pjdfstest resource directory must be a built checkout, because the test
scripts locate the helper by walking up from `tests/`:

```bash
git clone https://github.com/pjd/pjdfstest
cd pjdfstest
autoreconf -ifs
./configure
make
```

Then, from this directory:

```bash
go run . --workload pjdfstest --workload-resource-pjdfstest /path/to/pjdfstest
```

The Lua resource directory must contain `src/` and `testes/`:

```bash
curl -fsSL -o lua.tar.gz https://www.lua.org/ftp/lua-5.4.8.tar.gz
curl -fsSL -o lua-tests.tar.gz https://www.lua.org/tests/lua-5.4.8-tests.tar.gz
mkdir -p lua-res
tar -xzf lua.tar.gz -C lua-res --strip-components=1
tar -xzf lua-tests.tar.gz -C lua-res
mv lua-res/lua-5.4.8-tests lua-res/testes
```

Workloads start their own server, so `--endpoint` is rejected. A passing
workload prints a short summary (transaction counts, build and test durations,
database checks); the workload log and the per-mount logs are kept under
`--work-root` on failure.
