module wsfs-core

go 1.25.0

// This is downstream fork carrying invasive optimizations specifically only
// for wsfs-core. See it's readme and git log.
replace github.com/coder/websocket => github.com/Kodecable/wsfs-core-coder-websocket v1.8.15-wsfs.1

require (
	github.com/spf13/cobra v1.10.2
	github.com/valyala/quicktemplate v1.8.0
	github.com/winfsp/cgofuse v1.6.0
	golang.org/x/sys v0.47.0
)

require (
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/lufia/plan9stats v0.0.0-20260627054121-477a66015f15 // indirect
	github.com/mattn/go-colorable v0.1.15 // indirect
	github.com/mattn/go-isatty v0.0.23 // indirect
	github.com/power-devops/perfstat v0.0.0-20240221224432-82ca36839d55 // indirect
	github.com/shoenig/go-m1cpu v0.2.2 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
)

require (
	github.com/BurntSushi/toml v1.6.0
	github.com/coder/websocket v1.8.15
	github.com/dustin/go-humanize v1.0.1
	github.com/hanwen/go-fuse/v2 v2.11.0
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/rs/zerolog v1.35.1
	github.com/shirou/gopsutil/v3 v3.24.5
	github.com/spf13/pflag v1.0.10
	github.com/thediveo/enumflag v0.10.1
	golang.org/x/crypto v0.54.0
	golang.org/x/sync v0.22.0
	golang.org/x/term v0.45.0
)
