module wsfs-core

go 1.26.0

// This is downstream fork carrying invasive optimizations specifically only
// for wsfs-core. See it's readme and git log.
replace github.com/coder/websocket => github.com/Kodecable/wsfs-core-coder-websocket v1.8.15-wsfs.1

require (
	github.com/coreos/go-systemd/v22 v22.7.0
	github.com/spf13/cobra v1.10.2
	github.com/valyala/quicktemplate v1.8.0
	github.com/winfsp/cgofuse v1.6.0
	golang.org/x/sys v0.50.0
)

require (
	github.com/mattn/go-colorable v0.1.16 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
)

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/coder/websocket v1.8.15
	github.com/dustin/go-humanize v1.1.0
	github.com/hanwen/go-fuse/v3 v3.0.0-rc1
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/rs/zerolog v1.35.1
	github.com/spf13/pflag v1.1.0
	github.com/thediveo/enumflag v0.10.1
	golang.org/x/crypto v0.59.0
	golang.org/x/sync v0.25.0
	golang.org/x/term v0.48.0
)
