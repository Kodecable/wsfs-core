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
`../../build/wsfs-linux-amd64`, then `../../build/wsfs`, then `wsfs` in `PATH`.
Use either `WSFS_BIN` or `--wsfs-bin` to override that selection for a different
build artifact. They are mutually exclusive.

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

Use `--work-root` to place local logs and retained artifacts elsewhere:

```bash
go run . --work-root /var/tmp/wsfs-blackbox
```

Run against an explicitly selected binary:

```bash
go run . --wsfs-bin ../../build/wsfs-linux-amd64
```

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

`--advanced` adds Linux-only xattr, `copy_file_range`, reflink, `renameat2`,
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
- full-file and range reflink clones;
- `RENAME_NOREPLACE` and `RENAME_EXCHANGE`;
- hole punching through `fallocate` while preserving file size;
- OFD lock conflict detection, query, release, and reacquisition.

Run this suite after changes to mount behavior, protocol handling, caching, or
the associated filesystem operation paths.
