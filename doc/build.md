# Build Guide

Use the Go version specified in [`src/go.mod`](../src/go.mod) or newer. Release builds also require [minify](https://github.com/tdewolff/minify) on `PATH`.

## Building from Source

Use `go run build.go` on any platform. In Bash or Zsh on Linux you can also use `./build.go` with the same options.

```bash
# Build the default targets in debug mode
go run build.go

# Build one target
go run build.go -o linux -a amd64

# Build release binaries for the default targets with an explicit version
go run build.go -m release -v 1.0.0

# Show help
go run build.go -h

# Remove the entire build directory
go run build.go -c
```

Both `-o` and `-a` default to `all`. When either is `all`, the builder selects matching entries from the default target list shown by `-h`.

## Embedded Linux

Four additional soft-float targets are available by specifying both `-o linux` and `-a ARCH` explicitly. They are excluded from default builds.

| Target | CPU | Go settings |
| --- | --- | --- |
| `linux/armsf` | ARMv7 | `GOARCH=arm GOARM=7,softfloat` |
| `linux/armv5sf` | ARMv5 | `GOARCH=arm GOARM=5,softfloat` |
| `linux/mipssf` | 32-bit MIPS, big-endian | `GOARCH=mips GOMIPS=softfloat` |
| `linux/mipslesf` | 32-bit MIPS, little-endian | `GOARCH=mipsle GOMIPS=softfloat` |

Use `-t` to pass additional comma-separated Go build tags. On a device that only serves files, `-t noclient` removes the `mount` command and its client and FUSE dependencies. The output filename is unchanged.

```bash
# Build a server-only release for little-endian MIPS
go run build.go -m release -o linux -a mipslesf -t noclient

# Optionally compress a separate copy
upx --best --lzma -o build/output/wsfs-linux-mipslesf.upx build/output/wsfs-linux-mipslesf
```

UPX can substantially reduce the executable size at the cost of slower startup and extra memory use. In one Linux amd64 test, the idle server used about 6 MiB more anonymous memory after UPX compression. The cost varies by device and build. On UBIFS or JFFS2 with compression enabled, the difference in actual flash usage may be small.

You can also consider [WSFS-Core-RS](https://github.com/Kodecable/wsfs-core-rs) for Linux server builds on `amd64v3`, `amd64`, `arm64`, `arm`, or `armsf`. Cross-compiling it for other architectures is not recommended.

## Output

Binaries go to `build/output/`, for example `build/output/wsfs-linux-amd64` and `build/output/wsfs-windows-amd64.exe`.

## Reproducible Builds

Release binaries (`-m release`) are reproducible across machines and build directories when built from the same clean Git commit using the same:

- Go version (inspect an existing binary with `wsfs version` or `go version -m`)
- `minify` version
- `-v` version value
- `-t` build tags
