# Linux server performance tests

This runner starts a local WSFS server for each case and drives a single
WSFS.draft.12 connection over TCP loopback. It requires no mount or FUSE.
For transfers through an actual mount, see [mount-perf](../mount-perf/).

The client uses a blocking socket with unix.Read and unix.Write. It sends
one masked WebSocket binary frame per request. Measurements include client
processing, TCP, WebSocket framing and server work.

## Run

Use Linux, Go 1.26 or newer, taskset, getconf, a readable /proc and a WSFS
binary with quick-serve support. Run from this directory.

```sh
go run . --list
go run . --case randread-1
go run . --wsfs-bin ../../build/output/wsfs-linux-amd64 > results.jsonl
go run . --case randread-1=30s,randwrite-16,seqread-1 --duration 20s
```

The default binary search order is ../../build/output/wsfs-linux-GOARCH,
../../build/output/wsfs and then wsfs on PATH. Use --wsfs-bin to compare
different builds or compatible servers. The server inherits your environment.
Use --show-server-log to include successful server logs on stderr.

| Workload | Depth 1 | Depth 16 | Command |
| --- | --- | --- | --- |
| Random read | randread-1 | randread-16 | ReadAt |
| Random write | randwrite-1 | randwrite-16 | WriteAt |
| Sequential read | seqread-1 | seqread-16 | Read |

By default all six cases run serially, taking about seven minutes. Each case
warms up for **60 seconds** and measures for **10 seconds**. Use --duration
to change the measurement time or name=duration to override it per case.
A new server process and a private temporary directory isolate each case.
The runner removes its own directory at the end.

## Environment

- The default --work-dir is ../../run/server-perf. Choose a directory on
  the filesystem under test with room for a 64 MiB file. Results identify
  btrfs and tmpfs by name and other filesystems by type number.
- The runner prefers performance cores when CPU topology is available.
  It reserves a physical core for the client, avoiding its SMT siblings on
  the server. It falls back to available logical CPUs on constrained hosts.
  If only one CPU is available, both processes share it.
- To override placement, supply both --server-cpus and --client-cpus, for
  example `--server-cpus 0-9 --client-cpus 10`. Both masks apply to whole
  processes, including runtime threads. Keep CPU placement and the working
  filesystem constant across runs. Alternate the order of builds and repeat
  measurements to check for drift.

## Measurement

The harness writes and syncs the full 64 MiB fixture before starting the
server. Requests access aligned 4 KiB blocks. Each reply immediately frees
a slot for the next request, even when replies arrive out of order. Random
writes avoid overlapping in-flight blocks. Sequential reads share a file
offset and drain before seeking back to zero at EOF. Rewinds count toward
elapsed time and do not count as data operations.

The transition to measurement keeps requests in flight and preserves the
file cursor, random sequence and write versions. At the end the client stops
issuing requests and checks all remaining replies. It checks block markers
and sizes, verifies write versions against the local file, and requires all
pages to be resident at the final mincore snapshot. This snapshot cannot
establish continuous residency. Writes measure buffered acknowledgements
without an fsync per request.

Progress goes to stderr. Each successful case writes one JSON object to
stdout. Errors stop the run with a nonzero status.

- WarmupSubmitted and Submitted use send times. Completed, IOPS and MiBs
  use completions in the measurement window. A request that straddles the
  start contributes its full round-trip latency. P50us, P95us, P99us and
  P999us use logarithmic histogram lower bounds with less than 0.8% bucket
  error.
- Samples include the measurement start, one-second intervals and a final
  sample after draining. AtMS is elapsed time. RSSKiB and Threads are server
  snapshots. CPUSeconds, ReadBytes and WriteBytes are server deltas from
  /proc. The byte counts refer to storage I/O, separate from WSFS payload.
- ClientCPUSeconds, ClientVoluntarySwitches and ClientInvoluntarySwitches
  are client process deltas. ClientCPUusPerOp and ServerCPUusPerOp divide
  the CPU deltas by Completed. They include drain overhead and are less
  precise for short measurements.

## Development

Register a timedCase or fixedCase in cases.go. A timed callback runs once,
starting immediately and using the supplied period to select completions.
A fixed workload gets a separate warmup callback, runs to completion and
rejects a per-case time override. The registry currently contains only the
six timed cases above. Reuse prepareFile, residentPages and slide for file
workloads. Protocol handling lives in protocol.go.

```sh
go vet ./...
go test ./...
go test -race ./...
```
