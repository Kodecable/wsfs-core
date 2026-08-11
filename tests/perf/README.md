# Linux Performance Analysis

This directory is a Linux-only end-to-end performance harness for one large,
continuous file transfer through a real WSFS mount.

## What A Run Captures

- `result.json`: exact configuration, service PIDs, wall-clock throughput,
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

The harness enables Go pprof capture by default (`--go-pprof=true`). It passes
distinct loopback `--debug-pprof` addresses to the server and mount client, so
the supplied `wsfs` binary must be a debug build. Disable this only when
profiling a release binary that does not register `--debug-pprof`:

```shell
go run . --go-pprof=false --wsfs-bin /path/to/release-wsfs
```

## Reproducibility

This is a deliberately favorable local loopback workload. On heterogeneous
Intel CPUs, scheduler placement on performance and efficiency cores can
materially affect its throughput. Bind both sides of a comparison to the same
set of independent performance cores rather than comparing unpinned runs.

For example, on a host where CPUs `2,4,6,8,10` are separate performance cores:

```shell
taskset -c 2,4,6,8,10 go run . \
  --wsfs-bin ../../build/wsfs-linux-amd64 \
  --size 4GiB \
  --block-size 16MiB \
  --warmup 1 \
  --profile all
```

CPU numbering and core topology are host-specific. Inspect them with `lscpu
-e` before selecting a CPU set, and avoid placing the benchmark only on
hyperthread siblings of one physical core.

## Current Regression Baseline

This is the a controlled baseline, captured on 2026-08-11. It is for later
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

cd ../tests/perf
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

The results:

| Direction | Throughput | Go `alloc_space`: server / mount | `VmHWM`: server / mount |
| --- | ---: | ---: | ---: |
| upload | 563.08 MiB/s | 37,459,925 B / 72,234,650 B | 16,396,288 B / 16,973,824 B |
| download | 703.54 MiB/s | 7,939,889 B / 35,757,095 B | 16,396,288 B / 17,383,424 B |

`alloc_space` is the `allocs` pprof before/after delta for the measured
transfer, after warmup. `VmHWM` is read from `/proc/<pid>/status` before
server and mount exit. Because those processes are shared by both directions,
the download `VmHWM` is the cumulative process high-water mark through the
end of the complete run, not a reset per-direction counter.

## Build And Run

First build the binary with symbols retained. From the repository root:

```shell
./build.sh -o linux -a amd64 -m debug
```

Then run the harness from this directory:

```shell
cd tests/perf
go run . \
  --wsfs-bin ../../build/wsfs-linux-amd64 \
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
