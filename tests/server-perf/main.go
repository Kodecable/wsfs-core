//go:build linux

// Linux WSFS.draft.12 loopback benchmark, independent of the mount client.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

type selection struct {
	benchmark
	duration time.Duration
}

func selectCases(names string, d time.Duration) ([]selection, error) {
	index := map[string]benchmark{}
	for _, b := range registry {
		if b.name == "" || b.warm == nil || (b.timed == nil) == (b.fixed == nil) || index[b.name].name != "" {
			return nil, fmt.Errorf("invalid case registration %q", b.name)
		}
		index[b.name] = b
	}
	var chosen []selection
	if names == "" {
		for _, b := range registry {
			names += b.name + ","
		}
		names = strings.TrimSuffix(names, ",")
	}
	for _, item := range strings.Split(names, ",") {
		name, value, override := strings.Cut(item, "=")
		b, ok := index[name]
		if !ok {
			return nil, fmt.Errorf("unknown case %q (see -list)", name)
		}
		duration := d
		if b.fixed != nil {
			if override {
				return nil, fmt.Errorf("%s has a fixed workload", name)
			}
			duration = 0
		} else if override {
			var err error
			if duration, err = time.ParseDuration(value); err != nil {
				return nil, err
			}
		}
		if b.timed != nil && duration <= 0 {
			return nil, fmt.Errorf("%s needs a positive duration", name)
		}
		chosen = append(chosen, selection{b, duration})
	}
	return chosen, nil
}

type options struct {
	dir, serverCPUs, clientCPUs string
	hz                          int
	binary                      string
	showLog                     bool
}

type result struct {
	Filesystem                                                                  string
	Case, WSFSBin, ServerCPUs, ClientCPUs                                       string
	WarmupSeconds, Seconds                                                      float64
	WarmupSubmitted, Submitted, Completed                                       uint64
	IOPS, MiBs, P50us, P95us, P99us, P999us, ClientCPUusPerOp, ServerCPUusPerOp float64
	Pages, ResidentAfter                                                        int
	Samples                                                                     []sample
}

func runCase(ctx context.Context, opt options, b selection) (r result, err error) {
	r.Case = b.name
	r.WSFSBin = opt.binary
	r.ServerCPUs = opt.serverCPUs
	r.ClientCPUs = opt.clientCPUs
	r.WarmupSeconds = warmup.Seconds()
	dir, err := os.MkdirTemp(opt.dir, "wsfs-")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(dir)
	var fix *fixture
	if b.prepare != nil {
		fix, err = b.prepare(dir)
		if err != nil {
			return r, err
		}
		if fix.close != nil {
			defer fix.close()
		}
		r.Pages = fix.pages
	}
	var fs unix.Statfs_t
	if err = unix.Statfs(dir, &fs); err != nil {
		return r, err
	}
	switch uint32(fs.Type) {
	case unix.TMPFS_MAGIC:
		r.Filesystem = "tmpfs"
	case unix.BTRFS_SUPER_MAGIC:
		r.Filesystem = "btrfs"
	default:
		r.Filesystem = fmt.Sprintf("%#x", fs.Type)
	}
	p, err := launch(ctx, opt.binary, dir, opt.serverCPUs)
	if err != nil {
		return r, err
	}

	defer func() {
		stopErr := p.stop()
		if err == nil {
			err = stopErr
		}
		if opt.showLog && err == nil {
			fmt.Fprint(os.Stderr, p.log.String())
		}
		if err != nil {
			err = fmt.Errorf("%w\n%s", err, p.log.String())
		}
	}()
	s, err := connect(ctx, p.addr)
	if err != nil {
		return r, err
	}
	defer s.close()
	if fix != nil && fix.open != nil {
		if err = fix.open(ctx, s); err != nil {
			return r, err
		}
	}
	var m metrics
	var finish func() ([]sample, error)
	if b.timed != nil {
		phase, cancel := context.WithTimeout(ctx, warmup+b.duration+10*time.Second)
		window := period{start: time.Now().Add(warmup), duration: b.duration}
		finish = monitor(p.cmd.Process.Pid, opt.hz, window.start)
		m, err = b.timed(phase, s, window)
		cancel()
		r.WarmupSubmitted = m.warmSubmitted
	} else {
		warmCtx, cancel := context.WithTimeout(ctx, warmup+10*time.Second)
		warm, warmErr := b.warm(warmCtx, s, period{start: time.Now(), duration: warmup})
		cancel()
		if warmErr != nil {
			return r, fmt.Errorf("warmup: %w", warmErr)
		}
		r.WarmupSubmitted = warm.submitted

		start := time.Now()
		finish = monitor(p.cmd.Process.Pid, opt.hz, start)
		m, err = b.fixed(ctx, s)
		m.elapsed = time.Since(start)
	}
	samples, sampleErr := finish()
	if err != nil {
		return r, fmt.Errorf("measurement: %w", err)
	}
	if sampleErr != nil {
		return r, sampleErr
	}
	if m.completed == 0 {
		return r, fmt.Errorf("no requests completed during measurement")
	}
	r.Samples = samples

	r.Submitted = m.submitted
	r.Completed = m.completed
	r.Seconds = m.elapsed.Seconds()
	r.IOPS = float64(m.completed) / r.Seconds
	r.MiBs = float64(m.bytes) / (1 << 20) / r.Seconds
	r.P50us = m.percentile(500)
	r.P95us = m.percentile(950)
	r.P99us = m.percentile(990)
	r.P999us = m.percentile(999)
	r.ClientCPUusPerOp = samples[len(samples)-1].ClientCPUSeconds * 1e6 / float64(m.completed)
	r.ServerCPUusPerOp = samples[len(samples)-1].CPUSeconds * 1e6 / float64(m.completed)
	if fix != nil && fix.verify != nil {
		closing, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if r.ResidentAfter, err = fix.verify(closing, s); err != nil {
			return r, err
		}
	}
	return r, nil
}

func run() error {
	var opt options
	var names, server, client string
	var d time.Duration
	var listCases bool
	flag.StringVar(&names, "case", "", "comma-separated names with optional =duration (default all)")
	flag.DurationVar(&d, "duration", 10*time.Second, "measurement duration per timed case")
	flag.BoolVar(&listCases, "list", false, "list registered cases")
	flag.StringVar(&opt.binary, "wsfs-bin", defaultWSFSBinary(), "path to the WSFS server executable")
	flag.BoolVar(&opt.showLog, "show-server-log", false, "include server logs on stderr after each case")
	flag.StringVar(&server, "server-cpus", "", "server CPU list, e.g. 0-9")
	flag.StringVar(&client, "client-cpus", "", "client process CPU list, e.g. 10")
	flag.StringVar(&opt.dir, "work-dir", "../../run/server-perf", "parent directory on filesystem to measure")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", flag.Args())
	}
	if listCases {
		for _, b := range registry {
			kind := "timed"
			if b.fixed != nil {
				kind = "fixed"
			}
			fmt.Println(b.name, kind)
		}
		return nil
	}
	cases, err := selectCases(names, d)
	if err != nil {
		return err
	}
	if opt.binary, err = exec.LookPath(opt.binary); err != nil {
		return err
	}
	opt.serverCPUs, opt.clientCPUs, err = pinClient(server, client)
	if err != nil {
		return err
	}
	opt.dir, err = filepath.Abs(opt.dir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(opt.dir, 0700); err != nil {
		return err
	}
	hz, err := exec.Command("getconf", "CLK_TCK").Output()
	if err != nil {
		return err
	}
	opt.hz, err = strconv.Atoi(strings.TrimSpace(string(hz)))
	if err != nil || opt.hz <= 0 {
		return fmt.Errorf("invalid CLK_TCK %q", hz)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "server CPU %s, client CPU %s; fixed warmup %s\n", opt.serverCPUs, opt.clientCPUs, warmup)
	enc := json.NewEncoder(os.Stdout)
	for _, b := range cases {
		if err = ctx.Err(); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%-14s %s ... ", b.name, b.duration)
		result, err := runCase(ctx, opt, b)
		if err != nil {
			return err
		}
		if err = enc.Encode(result); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%8.2f MiB/s  %9.0f IOPS  p50 %6.2f us  p99 %6.2f us\n", result.MiBs, result.IOPS, result.P50us, result.P99us)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func defaultWSFSBinary() string {
	for _, bin := range []string{"../../build/output/wsfs-linux-" + runtime.GOARCH, "../../build/output/wsfs"} {
		if _, err := exec.LookPath(bin); err == nil {
			return bin
		}
	}
	return "wsfs"
}

// Re-exec after pinning so even runtime threads created at startup inherit
// the client mask. Save the server mask before narrowing the allowed CPUs.
func pinClient(server, client string) (string, string, error) {
	const key = "_WSFS_SERVER_PERF_CPUS"
	if cpus, ok := os.LookupEnv(key); ok {
		os.Unsetenv(key)
		var mask unix.CPUSet
		if err := unix.SchedGetaffinity(0, &mask); err != nil {
			return "", "", err
		}
		return cpus, list(mask), nil
	}
	srv, cli, err := affinity(server, client)
	if err != nil {
		return "", "", err
	}
	exe, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err = unix.SchedSetaffinity(0, &cli); err != nil {
		return "", "", err
	}
	return "", "", unix.Exec(exe, os.Args, append(os.Environ(), key+"="+list(srv)))
}
