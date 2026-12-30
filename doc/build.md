# Build Guide

Use the Go version specified in [`src/go.mod`](../src/go.mod) or newer. Release builds also require [minify](https://github.com/tdewolff/minify) on `PATH`.

## Building from Source

Use `go run build.go` on any platform. In Bash or Zsh on Linux you can also use `./build.go` with the same options.

```bash
# Build all supported targets in debug mode
go run build.go

# Build one target
go run build.go -o linux -a amd64

# Build release binaries for all targets with an explicit version
go run build.go -m release -v 1.0.0

# Show help
go run build.go -h

# Remove the entire build directory
go run build.go -c
```

Both `-o` and `-a` default to `all`. Only supported combinations are built.

## Output

Binaries go to `build/output/`, for example `build/output/wsfs-linux-amd64` and `build/output/wsfs-windows-amd64.exe`.

## Reproducible Builds

Release binaries (`-m release`) are reproducible across machines and build directories when built from the same clean Git commit using the same:

- Go version (inspect an existing binary with `wsfs version` or `go version -m`)
- `minify` version
- `-v` version value
