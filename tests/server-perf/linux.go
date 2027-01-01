//go:build linux

package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const maxCPU = int(unsafe.Sizeof(unix.CPUSet{})) * 8

func parseCPUs(raw string) (unix.CPUSet, error) {
	var set unix.CPUSet
	for _, part := range strings.Split(strings.TrimSpace(raw), ",") {
		l, r, span := strings.Cut(part, "-")
		if !span {
			r = l
		}
		lo, e1 := strconv.Atoi(l)
		hi, e2 := strconv.Atoi(r)
		if e1 != nil || e2 != nil || lo < 0 || hi < lo || hi >= maxCPU {
			return set, fmt.Errorf("invalid CPU range %q", part)
		}
		for i := lo; i <= hi; i++ {
			set.Set(i)
		}
	}
	return set, nil
}

func list(set unix.CPUSet) string {
	var parts []string
	for i := 0; i < maxCPU; i++ {
		if set.IsSet(i) {
			parts = append(parts, strconv.Itoa(i))
		}
	}
	return strings.Join(parts, ",")
}

// Prefer performance cores and reserve one whole physical core for the client.
func affinity(server, client string) (unix.CPUSet, unix.CPUSet, error) {
	var allowed, s, c unix.CPUSet
	if err := unix.SchedGetaffinity(0, &allowed); err != nil {
		return s, c, err
	}
	if server != "" || client != "" {
		var err error
		if s, err = parseCPUs(server); err != nil {
			return s, c, err
		}
		if c, err = parseCPUs(client); err != nil {
			return s, c, err
		}
		for i := 0; i < maxCPU; i++ {
			if s.IsSet(i) && c.IsSet(i) || !allowed.IsSet(i) && (s.IsSet(i) || c.IsSet(i)) {
				return s, c, fmt.Errorf("overlapping or unavailable CPU %d", i)
			}
		}
		return s, c, nil
	}
	perf, _ := os.ReadFile("/sys/devices/cpu_core/cpus")
	preferred, _ := parseCPUs(string(perf))
	for _, mask := range []unix.CPUSet{preferred, allowed} {
		s.Zero()
		last := -1
		for i := 0; i < maxCPU; i++ {
			if mask.IsSet(i) && allowed.IsSet(i) {
				s.Set(i)
				last = i
			}
		}
		if last < 0 {
			continue
		}
		raw, _ := os.ReadFile(fmt.Sprintf("/sys/devices/system/cpu/cpu%d/topology/thread_siblings_list", last))
		siblings, _ := parseCPUs(string(raw))
		siblings.Set(last)
		for i := 0; i < maxCPU; i++ {
			if siblings.IsSet(i) && s.IsSet(i) {
				s.Clear(i)
				last = min(last, i)
			}
		}
		if s.Count() > 0 {
			c.Set(last)
			return s, c, nil
		}
	}
	// Constrained environments may have just one physical core.
	s = allowed
	for i := maxCPU - 1; i >= 0; i-- {
		if allowed.IsSet(i) {
			c.Set(i)
			if s.Count() > 1 {
				s.Clear(i)
			}
			break
		}
	}
	return s, c, nil
}

type serverProcess struct {
	cmd     *exec.Cmd
	log     bytes.Buffer
	done    chan struct{}
	waitErr error
	addr    string
}

func launch(ctx context.Context, bin, dir, cpus string) (*serverProcess, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command("taskset", "-c", cpus, bin, "quick-serve", addr, "-s", dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	p := &serverProcess{cmd: cmd, done: make(chan struct{}), addr: addr}
	cmd.Stdout = &p.log
	cmd.Stderr = &p.log
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { p.waitErr = cmd.Wait(); close(p.done) }()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			p.stop()
			return nil, ctx.Err()
		case <-p.done:
			return nil, fmt.Errorf("server exited: %v\n%s", p.waitErr, p.log.String())
		case <-timer.C:
			p.stop()
			return nil, fmt.Errorf("server startup timeout: %s", p.log.String())
		case <-tick.C:
			c, err := net.DialTimeout("tcp4", addr, 100*time.Millisecond)
			if err == nil {
				c.Close()
				return p, nil
			}
		}
	}
}

func (p *serverProcess) stop() error {
	select {
	case <-p.done:
		return fmt.Errorf("server exited early: %v", p.waitErr)
	default:
	}
	p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
		return p.waitErr
	case <-time.After(8 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
		return fmt.Errorf("server shutdown timeout")
	}
}

type sample struct {
	ClientCPUSeconds                                   float64
	ClientVoluntarySwitches, ClientInvoluntarySwitches int64
	AtMS                                               int64
	CPUSeconds                                         float64
	RSSKiB, Threads, ReadBytes, WriteBytes             uint64
}

func sampleProcess(pid, hz int) (sample, error) {
	var s sample
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &usage); err != nil {
		return s, err
	}
	s.ClientCPUSeconds = float64(usage.Utime.Nano()+usage.Stime.Nano()) / 1e9
	s.ClientVoluntarySwitches = int64(usage.Nvcsw)
	s.ClientInvoluntarySwitches = int64(usage.Nivcsw)
	root := fmt.Sprintf("/proc/%d", pid)
	raw, err := os.ReadFile(filepath.Join(root, "stat"))
	if err != nil {
		return s, err
	}
	fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
	if len(fields) < 22 {
		return s, fmt.Errorf("short proc stat")
	}
	parse := func(v string) uint64 {
		if err != nil {
			return 0
		}
		var n uint64
		n, err = strconv.ParseUint(v, 10, 64)
		return n
	}
	s.CPUSeconds = float64(parse(fields[11])+parse(fields[12])) / float64(hz)
	s.Threads = parse(fields[17])
	s.RSSKiB = parse(fields[21]) * uint64(os.Getpagesize()/1024)
	if err != nil {
		return s, err
	}
	raw, err = os.ReadFile(filepath.Join(root, "io"))
	if err != nil {
		return s, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, "read_bytes: "); ok {
			s.ReadBytes = parse(v)
		}
		if v, ok := strings.CutPrefix(line, "write_bytes: "); ok {
			s.WriteBytes = parse(v)
		}
	}
	return s, err
}

// Sample independently so no /proc reads interrupt the request stream.
func monitor(pid, hz int, start time.Time) func() ([]sample, error) {
	var samples []sample
	var err error
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		if delay := time.Until(start); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-stop:
				err = fmt.Errorf("measurement stopped before sampling")
				return
			}
		}
		first, sampleErr := sampleProcess(pid, hz)
		if sampleErr != nil {
			err = sampleErr
			return
		}
		samples = append(samples, sample{RSSKiB: first.RSSKiB, Threads: first.Threads})
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			final := false
			select {
			case <-tick.C:
			case <-stop:
				final = true
			}
			var s sample
			s, err = sampleProcess(pid, hz)
			if err != nil {
				return
			}
			s.AtMS = time.Since(start).Milliseconds()
			s.CPUSeconds -= first.CPUSeconds
			s.ClientCPUSeconds -= first.ClientCPUSeconds
			s.ClientVoluntarySwitches -= first.ClientVoluntarySwitches
			s.ClientInvoluntarySwitches -= first.ClientInvoluntarySwitches
			s.ReadBytes -= first.ReadBytes
			s.WriteBytes -= first.WriteBytes
			samples = append(samples, s)
			if final {
				return
			}
		}
	}()
	return func() ([]sample, error) { close(stop); <-done; return samples, err }
}
