# Linux Mount Performance Analysis

For direct protocol operations over loopback, see [server-perf](../server-perf/).

This directory is a Linux-only end-to-end performance harness for one large,
continuous file transfer through a real WSFS mount.

## What A Run Captures

- `result.json`: exact configuration, local WSFS process PIDs, wall-clock throughput,
  bytes, digest, profile errors, and FUSE connection ID.
- `profiles/upload/` and `profiles/download/`: separate sampled CPU call
  stacks and per-process counter summaries for each transfer direction. These
  are the inputs to CPU flame graphs.
- Each direction's profile directory also contains before/after `allocs` and
  `heap` protobuf snapshots for both `server` and `mount`, collected through
  their debug pprof listeners. `allocs` is the primary evidence for cumulative
  allocation churn; `heap` records the corresponding live heap view.
- `snapshots/fuse-upload.jsonl` and `snapshots/fuse-download.jsonl`: 100 ms
  samples of FUSE `waiting`, `max_background`, and `congestion_threshold`,
  together with the server and mount processes' `VmRSS`, for the corresponding
  transfer direction. Each measured run also records each process's `VmHWM`
  (peak resident set size) in `result.json` before the processes exit.
- `logs/`: service, mount, and `perf` diagnostics. A profile that cannot be
  started never silently disappears: its command error is in the corresponding
  log and in `result.json` when process startup itself fails.

Each measured upload includes `fsync(2)`, so its reported time includes remote
server sync completion. Download consumes and hashes every byte; it is not a
metadata-only or page-fault-free probe. The `--block-size` setting controls the
application's system-call size and is recorded independently from the WSFS
protocol frame size.

For a local `upload,download` run, the harness deletes the completed
`backend/upload.bin` before creating the download fixture. This keeps the
tmpfs data footprint to one transfer-sized file; deletion occurs after the
measured upload and is outside both timing windows. External-endpoint mode
never deletes the remote upload fixture.

The harness enables Go pprof capture by default (`--go-pprof=true`). In the
default local mode it passes distinct loopback `--debug-pprof` addresses to
the server and mount client. With `--endpoint`, it configures pprof only for
the local mount client. The supplied `wsfs` binary must be a debug build.
Disable this when profiling a release binary that does not register
`--debug-pprof`:

```shell
go run . --go-pprof=false --wsfs-bin /path/to/release-wsfs
```

## Test An Existing Endpoint

Pass `--endpoint` to skip the local `quick-serve` process and benchmark only
the mount client against an existing WSFS endpoint:

```shell
go run . \
  --endpoint 'wsfss://user:password@example.test/share/' \
  --wsfs-bin ../../build/output/wsfs-linux-amd64 \
  --size 4GiB \
  --block-size 16MiB \
  --profile all
```

In this mode, `perf`, Go pprof, RSS, and peak-memory capture apply only to the
local mount client. No server PID or server profile is recorded. Passwords in
the endpoint are replaced with `REDACTED` in `result.json`.

The endpoint must be writable. The harness uses `upload.bin` and
`download.bin` in the mounted endpoint directory, overwriting those names.
For a download run it first writes the requested test data through the mount;
fixture preparation and warmup are not included in measured download time.
Use `--mode upload` when the endpoint cannot retain a download fixture.

## Reproducibility

The default mode is a deliberately favorable local loopback workload. On
heterogeneous Intel CPUs, scheduler placement on performance and efficiency
cores can materially affect its throughput. Bind the local processes of both
sides of a comparison to the same set of independent performance cores rather
than comparing unpinned runs.

For example, on a host where CPUs `2,4,6,8,10` are separate performance cores:

```shell
taskset -c 2,4,6,8,10 go run . \
  --wsfs-bin ../../build/output/wsfs-linux-amd64 \
  --size 4GiB \
  --block-size 16MiB \
  --warmup 1 \
  --profile all
```

CPU numbering and core topology are host-specific. Inspect them with `lscpu
-e` before selecting a CPU set, and avoid placing the benchmark only on
hyperthread siblings of one physical core.

## Current Regression Baseline

This is a controlled baseline, captured on 2026-08-14. It is for later
performance-regression and optimization comparisons only. It is not a
performance reference for production workloads: the server and client
communicate over loopback, the output directory is on `/tmp` tmpfs, and the
transfer data is warmed through the page cache.

Host: 12th Gen Intel(R) Core(TM) i9-12900H, Linux `7.1.5-arch1-2`. 

Build and run commands:
```shell
cd src
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1 \
  go build -o /tmp/wsfs-current-vector-linux-amd64

cd ../tests/mount-perf
taskset -c 2,4,6,8,10 go run . \
  --wsfs-bin /tmp/wsfs-current-vector-linux-amd64 \
  --output /tmp/wsfs-perf-current-record-4g \
  --mode upload,download \
  --size 4GiB \
  --block-size 16MiB \
  --warmup 1 \
  --profile none \
  --go-pprof=true
```

Two complete runs were captured. The aggregated results are:

| Direction | Throughput, mean (range) | Go `alloc_space`, mean: server / mount | `VmHWM`, max: server / mount |
| --- | ---: | ---: | ---: |
| upload | 630.69 MiB/s | 28,690,261 B / 42,090,431 B | 16,474,112 B / 17,272,832 B |
| download | 865.89 MiB/s | 10,574,273 B / 40,214,526 B | 16,769,024 B / 17,326,080 B |

The means are arithmetic means of the two complete runs. `alloc_space` is the
`allocs` pprof before/after delta for the measured transfer, after warmup.
`VmHWM` is read from `/proc/<pid>/status` before server and mount exit; the
table retains the larger value from the two runs. Because those processes are
shared by both directions, each run's download `VmHWM` is the cumulative
process high-water mark through the end of that complete run, not a reset
per-direction counter.

## Build And Run

First build the binary with symbols retained. From the repository root:

```shell
./build.go -o linux -a amd64 -m debug
```

Then run the harness from this directory:

```shell
cd tests/mount-perf
go run . \
  --wsfs-bin ../../build/output/wsfs-linux-amd64 \
  --size 16GiB \
  --block-size 16MiB \
  --warmup 1 \
  --profile all
```

Use a distinct `--output` value for every comparison.

```shell
go run . --output ../../run/perf/baseline-8k --size 16GiB --profile all
go run . --output ../../run/perf/candidate-64k --size 16GiB --profile all
```

`perf record` may be refused by the host's perf policy. The harness preserves
the workload result and profiler diagnostic in that case. To allow the current
user to sample its own WSFS processes, the system administrator must choose a
policy appropriate for the host. A common temporary development setting is:

```shell
sudo sysctl -w kernel.perf_event_paranoid=1
```

The harness starts one DWARF call-graph `perf record` process for the server
and another for the mount at the same time. A host can permit `perf_event_open`
but still reject the sample ring-buffer mappings because
`kernel.perf_event_mlock_kb` is too small. The diagnostic is:

```text
Permission error mapping pages.
Consider increasing /proc/sys/kernel/perf_event_mlock_kb,
or try again with a smaller value of -m/--mmap_pages.
```

Check the relevant limits before treating an empty `*.cpu.perf.data` file as a
server or mount issue:

```shell
cat /proc/sys/kernel/perf_event_mlock_kb
cat /proc/sys/kernel/perf_event_paranoid
ulimit -l
```

When the host policy permits it, a temporary development setting that allowed
both concurrent WSFS profiles on the reference host was:

```shell
sudo sysctl -w kernel.perf_event_mlock_kb=16384
```

The necessary value depends on the host, thread count, and requested call
graph depth. Lowering perf's mmap-page count is the alternative when this host
setting cannot be changed, at the cost of a higher risk of lost samples.

A successful profile has a nonzero `*.cpu.perf.data` file and a corresponding
`Captured and wrote ...` line in `logs/perf-record-*.log`. The harness stops
the profiler with `SIGINT` after the transfer, so `signal: interrupt` in that
transfer's `result.json` artifact errors is expected and does not by itself
mean the CPU profile failed.

For kernel call chains, scheduler tracepoints, or a stricter host policy, run
the command under the locally approved privilege model. Do not change this
setting on a shared host without considering its security policy.
