//go:build linux

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const defaultTimeout = 30 * time.Minute

var pprofHTTPClient = &http.Client{Timeout: 15 * time.Second}

type config struct {
	wsfsBin   string
	endpoint  string
	outputDir string
	size      int64
	blockSize int
	modes     []string
	warmup    int
	timeout   time.Duration
	profile   profileMode
	goPprof   bool
}

type profileMode string

const (
	profileNone   profileMode = "none"
	profileStat   profileMode = "stat"
	profileRecord profileMode = "record"
	profileAll    profileMode = "all"
)

type result struct {
	StartedAt     time.Time        `json:"started_at"`
	FinishedAt    time.Time        `json:"finished_at"`
	Configuration resultConfig     `json:"configuration"`
	Processes     processResult    `json:"processes"`
	Runs          []transferResult `json:"runs"`
	Profiles      profileResult    `json:"profiles"`
	Fuse          fuseResult       `json:"fuse"`
}

type resultConfig struct {
	WSFSBin   string   `json:"wsfs_bin"`
	Endpoint  string   `json:"endpoint"`
	Size      int64    `json:"size_bytes"`
	BlockSize int      `json:"block_size_bytes"`
	Modes     []string `json:"modes"`
	Warmup    int      `json:"warmup_iterations"`
	Profile   string   `json:"profile"`
	GoPprof   bool     `json:"go_pprof"`
}

type processResult struct {
	ServerPID      int    `json:"server_pid,omitempty"`
	MountPID       int    `json:"mount_pid"`
	ServerPprofURL string `json:"server_pprof_url,omitempty"`
	MountPprofURL  string `json:"mount_pprof_url,omitempty"`
}

type transferResult struct {
	Mode       string           `json:"mode"`
	Iteration  int              `json:"iteration"`
	Elapsed    time.Duration    `json:"elapsed_ns"`
	Bytes      int64            `json:"bytes"`
	BytesPerS  float64          `json:"bytes_per_second"`
	MiBPerS    float64          `json:"mib_per_second"`
	SHA256     string           `json:"sha256"`
	Profiled   bool             `json:"profiled"`
	StartedAt  time.Time        `json:"started_at"`
	FinishedAt time.Time        `json:"finished_at"`
	Artifacts  profileArtifacts `json:"artifacts"`
	Memory     transferMemory   `json:"memory"`
}

type profileResult struct {
	Requested string `json:"requested"`
}

type transferMemory struct {
	Server *processMemory `json:"server,omitempty"`
	Mount  processMemory  `json:"mount"`
}

type processMemory struct {
	VmHWMBytes uint64 `json:"vm_hwm_bytes,omitempty"`
}

type profileArtifacts struct {
	Directory       string   `json:"directory"`
	FuseSamplesPath string   `json:"fuse_samples_path,omitempty"`
	PprofFiles      []string `json:"pprof_files,omitempty"`
	Errors          []string `json:"errors,omitempty"`
}

type fuseResult struct {
	ConnectionID uint64 `json:"connection_id,omitempty"`
	SampleError  string `json:"sample_error,omitempty"`
}

func main() {
	cfg, err := parseFlags()
	if err != nil {
		fmt.Fprintln(os.Stderr, "perf harness:", err)
		os.Exit(2)
	}
	if err := run(cfg); err != nil {
		fmt.Fprintln(os.Stderr, "perf harness:", err)
		os.Exit(1)
	}
}

func parseFlags() (config, error) {
	var (
		wsfsBin   = flag.String("wsfs-bin", defaultWSFSBinary(), "Path to the wsfs executable")
		endpoint  = flag.String("endpoint", "", "Mount this WSFS endpoint instead of starting a local server")
		outputDir = flag.String("output", defaultOutputDir(), "Directory to retain this run's artifacts")
		sizeText  = flag.String("size", "4GiB", "Bytes transferred per measured run; accepts B, KiB, MiB, GiB, or TiB")
		blockText = flag.String("block-size", "16MiB", "Application read/write buffer size")
		modesText = flag.String("mode", "upload,download", "Comma-separated transfer modes: upload,download")
		warmup    = flag.Int("warmup", 1, "Unprofiled warmup iterations per mode")
		timeout   = flag.Duration("timeout", defaultTimeout, "Timeout for one transfer")
		profile   = flag.String("profile", string(profileAll), "Profiling: none, stat, record, or all")
		goPprof   = flag.Bool("go-pprof", true, "Collect debug Go allocs and heap snapshots from local WSFS processes")
	)
	flag.Parse()

	size, err := parseBytes(*sizeText)
	if err != nil || size <= 0 {
		return config{}, fmt.Errorf("invalid --size %q", *sizeText)
	}
	blockSize64, err := parseBytes(*blockText)
	if err != nil || blockSize64 <= 0 || blockSize64 > int64(int(^uint(0)>>1)) {
		return config{}, fmt.Errorf("invalid --block-size %q", *blockText)
	}
	modes, err := parseModes(*modesText)
	if err != nil {
		return config{}, err
	}
	if *warmup < 0 {
		return config{}, fmt.Errorf("--warmup must not be negative")
	}
	if *timeout <= 0 {
		return config{}, fmt.Errorf("--timeout must be positive")
	}
	mode := profileMode(*profile)
	switch mode {
	case profileNone, profileStat, profileRecord, profileAll:
	default:
		return config{}, fmt.Errorf("invalid --profile %q", *profile)
	}
	if runtime.GOOS != "linux" {
		return config{}, errors.New("this harness is supported only on Linux")
	}
	return config{
		wsfsBin: *wsfsBin, endpoint: strings.TrimSpace(*endpoint), outputDir: *outputDir, size: size, blockSize: int(blockSize64),
		modes: modes, warmup: *warmup, timeout: *timeout, profile: mode, goPprof: *goPprof,
	}, nil
}

func run(cfg config) (runErr error) {
	root, err := filepath.Abs(cfg.outputDir)
	if err != nil {
		return fmt.Errorf("resolve output directory: %w", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	for _, dir := range []string{"backend", "mount", "logs", "profiles", "snapshots"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return fmt.Errorf("create artifact directory %s: %w", dir, err)
		}
	}

	res := result{
		StartedAt:     time.Now(),
		Configuration: resultConfig{WSFSBin: cfg.wsfsBin, Endpoint: sanitizedEndpoint(cfg.endpoint), Size: cfg.size, BlockSize: cfg.blockSize, Modes: cfg.modes, Warmup: cfg.warmup, Profile: string(cfg.profile), GoPprof: cfg.goPprof},
		Profiles:      profileResult{Requested: string(cfg.profile)},
	}
	defer func() {
		res.FinishedAt = time.Now()
		if err := writeJSON(filepath.Join(root, "result.json"), res); err != nil && runErr == nil {
			runErr = fmt.Errorf("write result: %w", err)
		}
	}()

	endpoint := cfg.endpoint
	var server *managedProcess
	var serverPprof pprofTarget
	if endpoint == "" {
		port, err := reservePort()
		if err != nil {
			return err
		}
		serverArgs := []string{"quick-serve", "--storage", filepath.Join(root, "backend"), "--level", "warning", "--no-log-color"}
		if cfg.goPprof {
			pprofPort, err := reservePort()
			if err != nil {
				return fmt.Errorf("reserve server pprof port: %w", err)
			}
			serverPprof = newPprofTarget("server", pprofPort)
			serverArgs = append(serverArgs, "--debug-pprof", serverPprof.address)
			res.Processes.ServerPprofURL = serverPprof.url
		}
		serverArgs = append(serverArgs, fmt.Sprintf("127.0.0.1:%d", port))
		server, err = startProcess("server", filepath.Join(root, "logs", "server.log"), cfg.wsfsBin, serverArgs...)
		if err != nil {
			return err
		}
		defer stopProcess(server)
		res.Processes.ServerPID = server.pid()
		if err := waitTCP(port, server, 15*time.Second); err != nil {
			return err
		}
		if cfg.goPprof {
			if err := waitPprof(serverPprof, server, 15*time.Second); err != nil {
				return err
			}
		}
		endpoint = fmt.Sprintf("wsfs://127.0.0.1:%d/", port)
		res.Configuration.Endpoint = endpoint
	}

	mountRoot := filepath.Join(root, "mount")
	mountArgs := []string{"mount", "--struct-timeout", "0", "--level", "warning", "--no-log-color"}
	var mountPprof pprofTarget
	if cfg.goPprof {
		pprofPort, err := reservePort()
		if err != nil {
			return fmt.Errorf("reserve mount pprof port: %w", err)
		}
		mountPprof = newPprofTarget("mount", pprofPort)
		mountArgs = append(mountArgs, "--debug-pprof", mountPprof.address)
		res.Processes.MountPprofURL = mountPprof.url
	}
	mountArgs = append(mountArgs, endpoint, mountRoot)
	mount, err := startProcess("mount", filepath.Join(root, "logs", "mount.log"), cfg.wsfsBin, mountArgs...)
	if err != nil {
		return err
	}
	defer stopMount(mountRoot, mount)
	res.Processes.MountPID = mount.pid()
	if err := waitMount(mountRoot, mount, 20*time.Second); err != nil {
		return err
	}
	if cfg.goPprof {
		if err := waitPprof(mountPprof, mount, 15*time.Second); err != nil {
			return err
		}
	}

	if id, err := fuseConnectionID(mountRoot); err != nil {
		res.Fuse.SampleError = err.Error()
	} else {
		res.Fuse.ConnectionID = id
	}

	for _, mode := range cfg.modes {
		profileDir := filepath.Join(root, "profiles", mode)
		if err := os.MkdirAll(profileDir, 0o755); err != nil {
			return fmt.Errorf("create %s profile directory: %w", mode, err)
		}
		if err := prepareTransfer(root, mode, cfg.size, cfg.blockSize, cfg.endpoint != ""); err != nil {
			return fmt.Errorf("prepare %s: %w", mode, err)
		}
		for i := 0; i < cfg.warmup; i++ {
			if _, err := transfer(cfg, root, mode, false); err != nil {
				return fmt.Errorf("warmup %s iteration %d: %w", mode, i+1, err)
			}
		}

		artifacts := profileArtifacts{Directory: filepath.ToSlash(filepath.Join("profiles", mode))}
		pprofTargets := []pprofTarget{serverPprof, mountPprof}
		if cfg.goPprof {
			files, errors := capturePprofSnapshots(profileDir, artifacts.Directory, "before", pprofTargets)
			artifacts.PprofFiles = append(artifacts.PprofFiles, files...)
			artifacts.Errors = append(artifacts.Errors, errors...)
		}
		profilers, profileErrors := startProfilers(cfg.profile, profileDir, filepath.Join(root, "logs"), mode, server.pid(), mount.pid())
		artifacts.Errors = append(artifacts.Errors, profileErrors...)
		samplesPath := filepath.Join(root, "snapshots", "fuse-"+mode+".jsonl")
		stopSampling, sampleErr := startFuseSampling(samplesPath, res.Fuse.ConnectionID, server.pid(), mount.pid())
		if sampleErr != nil {
			artifacts.Errors = append(artifacts.Errors, sampleErr.Error())
		} else {
			artifacts.FuseSamplesPath = filepath.ToSlash(filepath.Join("snapshots", "fuse-"+mode+".jsonl"))
		}
		runResult, err := transfer(cfg, root, mode, cfg.profile != profileNone)
		stopSampling()
		artifacts.Errors = append(artifacts.Errors, profilers.stop()...)
		memory, memoryErrors := captureTransferMemory(server.pid(), mount.pid())
		artifacts.Errors = append(artifacts.Errors, memoryErrors...)
		if cfg.goPprof {
			files, errors := capturePprofSnapshots(profileDir, artifacts.Directory, "after", pprofTargets)
			artifacts.PprofFiles = append(artifacts.PprofFiles, files...)
			artifacts.Errors = append(artifacts.Errors, errors...)
		}
		if err != nil {
			return fmt.Errorf("measured %s: %w", mode, err)
		}
		runResult.Iteration = 1
		runResult.Artifacts = artifacts
		runResult.Memory = memory
		res.Runs = append(res.Runs, runResult)
		fmt.Printf("%s: %.2f MiB/s, %d bytes in %s\n", runResult.Mode, runResult.MiBPerS, runResult.Bytes, runResult.Elapsed)
	}
	return nil
}

func prepareTransfer(root, mode string, size int64, blockSize int, externalEndpoint bool) error {
	switch mode {
	case "upload":
		err := os.Remove(filepath.Join(root, "mount", "upload.bin"))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	case "download":
		if !externalEndpoint {
			err := os.Remove(filepath.Join(root, "backend", "upload.bin"))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("remove completed upload fixture: %w", err)
			}
		}
		base := "backend"
		if externalEndpoint {
			base = "mount"
		}
		return writePatternFile(filepath.Join(root, base, "download.bin"), size, blockSize)
	default:
		return fmt.Errorf("unknown mode %q", mode)
	}
}

func transfer(cfg config, root, mode string, profiled bool) (transferResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cfg.timeout)
	defer cancel()
	startedAt := time.Now()
	var (
		bytesWritten int64
		digest       [sha256.Size]byte
		err          error
	)
	switch mode {
	case "upload":
		bytesWritten, digest, err = upload(ctx, filepath.Join(root, "mount", "upload.bin"), cfg.size, cfg.blockSize)
	case "download":
		bytesWritten, digest, err = download(ctx, filepath.Join(root, "mount", "download.bin"), cfg.size, cfg.blockSize)
	default:
		err = fmt.Errorf("unknown mode %q", mode)
	}
	finishedAt := time.Now()
	if err != nil {
		return transferResult{}, err
	}
	if bytesWritten != cfg.size {
		return transferResult{}, fmt.Errorf("short %s: got %d bytes, want %d", mode, bytesWritten, cfg.size)
	}
	elapsed := finishedAt.Sub(startedAt)
	if elapsed <= 0 {
		return transferResult{}, errors.New("non-positive elapsed time")
	}
	return transferResult{
		Mode: mode, Elapsed: elapsed, Bytes: bytesWritten,
		BytesPerS: float64(bytesWritten) / elapsed.Seconds(), MiBPerS: float64(bytesWritten) / (1 << 20) / elapsed.Seconds(),
		SHA256: fmt.Sprintf("%x", digest), Profiled: profiled, StartedAt: startedAt, FinishedAt: finishedAt,
	}, nil
}

func upload(ctx context.Context, path string, size int64, blockSize int) (int64, [sha256.Size]byte, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, [sha256.Size]byte{}, err
	}
	defer f.Close()
	buf := patternBlock(blockSize)
	hash := sha256.New()
	var total int64
	for total < size {
		if err := ctx.Err(); err != nil {
			return total, [sha256.Size]byte{}, err
		}
		chunk := buf
		if remaining := size - total; int64(len(chunk)) > remaining {
			chunk = chunk[:remaining]
		}
		n, err := writeFull(f, chunk)
		total += int64(n)
		_, _ = hash.Write(chunk[:n])
		if err != nil {
			return total, [sha256.Size]byte{}, err
		}
	}
	if err := f.Sync(); err != nil {
		return total, [sha256.Size]byte{}, err
	}
	var digest [sha256.Size]byte
	copy(digest[:], hash.Sum(nil))
	return total, digest, nil
}

func download(ctx context.Context, path string, want int64, blockSize int) (int64, [sha256.Size]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, [sha256.Size]byte{}, err
	}
	defer f.Close()
	buf := make([]byte, blockSize)
	hash := sha256.New()
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, [sha256.Size]byte{}, err
		}
		n, readErr := f.Read(buf)
		if n > 0 {
			total += int64(n)
			_, _ = hash.Write(buf[:n])
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return total, [sha256.Size]byte{}, readErr
		}
	}
	if total != want {
		return total, [sha256.Size]byte{}, fmt.Errorf("unexpected download size %d, want %d", total, want)
	}
	var digest [sha256.Size]byte
	copy(digest[:], hash.Sum(nil))
	return total, digest, nil
}

func writePatternFile(path string, size int64, blockSize int) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := patternBlock(blockSize)
	var total int64
	for total < size {
		chunk := buf
		if remaining := size - total; int64(len(chunk)) > remaining {
			chunk = chunk[:remaining]
		}
		n, err := writeFull(f, chunk)
		total += int64(n)
		if err != nil {
			return err
		}
	}
	return f.Sync()
}

func patternBlock(size int) []byte {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 17) % 251)
	}
	return buf
}

func writeFull(w io.Writer, data []byte) (int, error) {
	total := 0
	for len(data) > 0 {
		n, err := w.Write(data)
		total += n
		data = data[n:]
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}

type managedProcess struct {
	name string
	cmd  *exec.Cmd
	done chan error
}

func startProcess(name, logPath, program string, args ...string) (*managedProcess, error) {
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(program, args...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	p := &managedProcess{name: name, cmd: cmd, done: make(chan error, 1)}
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		p.done <- err
	}()
	return p, nil
}

func (p *managedProcess) pid() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return -1
	}
	return p.cmd.Process.Pid
}

func (p *managedProcess) exited() (bool, error) {
	select {
	case err := <-p.done:
		p.done <- err
		return true, err
	default:
		return false, nil
	}
}

func stopProcess(p *managedProcess) {
	_ = stopProcessAndWait(p)
}

func stopProcessAndWait(p *managedProcess) error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	if exited, err := p.exited(); exited {
		return err
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case err := <-p.done:
		return err
	case <-time.After(5 * time.Second):
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-p.done:
		return err
	case <-time.After(2 * time.Second):
		_ = p.cmd.Process.Kill()
		return <-p.done
	}
}

func stopMount(mountRoot string, mount *managedProcess) {
	stopProcess(mount)
	if isMounted(mountRoot) {
		_ = exec.Command("fusermount3", "-u", mountRoot).Run()
		if isMounted(mountRoot) {
			_ = exec.Command("umount", mountRoot).Run()
		}
	}
}

func reservePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("reserve server port: %w", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func waitTCP(port int, server *managedProcess, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if exited, exitErr := server.exited(); exited {
			return fmt.Errorf("server exited before ready: %w", exitErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("server did not become ready")
}

func waitMount(mountRoot string, mount *managedProcess, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if isMounted(mountRoot) {
			if _, err := os.ReadDir(mountRoot); err == nil {
				return nil
			}
		}
		if exited, exitErr := mount.exited(); exited {
			return fmt.Errorf("mount exited before ready: %w", exitErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("mount did not become ready")
}

type pprofTarget struct {
	name    string
	address string
	url     string
}

func newPprofTarget(name string, port int) pprofTarget {
	address := fmt.Sprintf("127.0.0.1:%d", port)
	return pprofTarget{name: name, address: address, url: "http://" + address}
}

func waitPprof(target pprofTarget, process *managedProcess, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		response, err := pprofHTTPClient.Get(target.url + "/debug/pprof/")
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
		}
		if exited, exitErr := process.exited(); exited {
			return fmt.Errorf("%s exited before debug pprof was ready: %w", target.name, exitErr)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("%s debug pprof did not become ready at %s", target.name, target.address)
}

func capturePprofSnapshots(profileDir, relativeProfileDir, point string, targets []pprofTarget) ([]string, []string) {
	var files []string
	var errors []string
	for _, target := range targets {
		if target.url == "" {
			continue
		}
		for _, profileName := range []string{"allocs", "heap"} {
			filename := target.name + "." + profileName + "." + point + ".pb.gz"
			path := filepath.Join(profileDir, filename)
			response, err := pprofHTTPClient.Get(target.url + "/debug/pprof/" + profileName)
			if err != nil {
				errors = append(errors, fmt.Sprintf("capture %s %s %s: %v", target.name, profileName, point, err))
				continue
			}
			if response.StatusCode != http.StatusOK {
				_, _ = io.Copy(io.Discard, response.Body)
				_ = response.Body.Close()
				errors = append(errors, fmt.Sprintf("capture %s %s %s: HTTP %s", target.name, profileName, point, response.Status))
				continue
			}
			file, err := os.Create(path)
			if err == nil {
				_, err = io.Copy(file, response.Body)
				closeErr := file.Close()
				if err == nil {
					err = closeErr
				}
			}
			_ = response.Body.Close()
			if err != nil {
				errors = append(errors, fmt.Sprintf("write %s %s %s: %v", target.name, profileName, point, err))
				continue
			}
			files = append(files, filepath.ToSlash(filepath.Join(relativeProfileDir, filename)))
		}
	}
	return files, errors
}

func isMounted(mountRoot string) bool {
	_, err := fuseConnectionID(mountRoot)
	return err == nil
}

func fuseConnectionID(mountRoot string) (uint64, error) {
	abs, err := filepath.Abs(mountRoot)
	if err != nil {
		return 0, err
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, " - ", 2)
		if len(parts) != 2 {
			continue
		}
		left, right := strings.Fields(parts[0]), strings.Fields(parts[1])
		if len(left) < 5 || len(right) == 0 || (right[0] != "fuse" && !strings.HasPrefix(right[0], "fuse.")) {
			continue
		}
		target, err := unescapeMountPath(left[4])
		if err != nil || target != filepath.Clean(abs) {
			continue
		}
		device := strings.SplitN(left[2], ":", 2)
		if len(device) != 2 || device[0] != "0" {
			continue
		}
		id, err := strconv.ParseUint(device[1], 10, 64)
		if err == nil && id != 0 {
			return id, nil
		}
	}
	return 0, fmt.Errorf("FUSE mountpoint %q not found", mountRoot)
}

func unescapeMountPath(value string) (string, error) {
	var out strings.Builder
	for i := 0; i < len(value); i++ {
		if value[i] != '\\' {
			out.WriteByte(value[i])
			continue
		}
		if i+3 >= len(value) {
			return "", errors.New("invalid mountinfo escape")
		}
		v, err := strconv.ParseUint(value[i+1:i+4], 8, 8)
		if err != nil {
			return "", err
		}
		out.WriteByte(byte(v))
		i += 3
	}
	return out.String(), nil
}

type profilerSet struct {
	processes []*managedProcess
}

func startProfilers(mode profileMode, profileDir, logsDir, phase string, serverPID, mountPID int) (profilerSet, []string) {
	if mode == profileNone {
		return profilerSet{}, nil
	}
	var set profilerSet
	var errs []string
	start := func(name string, args ...string) {
		p, err := startProcess(name, filepath.Join(logsDir, name+"-"+phase+".log"), "perf", args...)
		if err != nil {
			errs = append(errs, fmt.Sprintf("start %s: %v", name, err))
			return
		}
		set.processes = append(set.processes, p)
	}
	for _, target := range []struct {
		name string
		pid  int
	}{{"server", serverPID}, {"mount", mountPID}} {
		if target.pid <= 0 {
			continue
		}
		if mode == profileStat || mode == profileAll {
			start("perf-stat-"+target.name,
				"stat", "--output", filepath.Join(profileDir, target.name+".stat.csv"), "-x,",
				"-e", "task-clock,cycles,instructions,cache-misses,context-switches,cpu-migrations,page-faults",
				"-p", strconv.Itoa(target.pid))
		}
		if mode == profileRecord || mode == profileAll {
			start("perf-record-"+target.name,
				"record", "--output", filepath.Join(profileDir, target.name+".cpu.perf.data"),
				"--call-graph", "dwarf,8192", "-F", "199", "-p", strconv.Itoa(target.pid))
		}
	}
	time.Sleep(250 * time.Millisecond)
	return set, errs
}

func (p profilerSet) stop() []string {
	var errs []string
	for _, proc := range p.processes {
		if err := stopProcessAndWait(proc); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", proc.name, err))
		}
	}
	return errs
}

func startFuseSampling(path string, connectionID uint64, serverPID, mountPID int) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return func() {}, err
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(done)
		defer f.Close()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			writeFuseSample(f, connectionID, serverPID, mountPID)
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		once.Do(func() { close(stop) })
		<-done
	}, nil
}

func writeFuseSample(w io.Writer, id uint64, serverPID, mountPID int) {
	sample := map[string]any{"time": time.Now().Format(time.RFC3339Nano)}
	if id != 0 {
		base := filepath.Join("/sys/fs/fuse/connections", strconv.FormatUint(id, 10))
		sample["connection_id"] = id
		for _, name := range []string{"waiting", "max_background", "congestion_threshold"} {
			data, err := os.ReadFile(filepath.Join(base, name))
			if err != nil {
				sample[name+"_error"] = err.Error()
				continue
			}
			value, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
			if err != nil {
				sample[name+"_error"] = err.Error()
				continue
			}
			sample[name] = value
		}
	}
	for _, process := range []struct {
		name string
		pid  int
	}{{"server", serverPID}, {"mount", mountPID}} {
		if process.pid <= 0 {
			continue
		}
		rss, err := readProcStatusKiB(process.pid, "VmRSS")
		if err != nil {
			sample[process.name+"_rss_error"] = err.Error()
			continue
		}
		sample[process.name+"_rss_bytes"] = rss * 1024
	}
	encoded, err := json.Marshal(sample)
	if err == nil {
		_, _ = fmt.Fprintln(w, string(encoded))
	}
}

func captureTransferMemory(serverPID, mountPID int) (transferMemory, []string) {
	var memory transferMemory
	var errors []string
	serverMemory := processMemory{}
	for _, process := range []struct {
		name string
		pid  int
		dst  *processMemory
	}{
		{name: "server", pid: serverPID, dst: &serverMemory},
		{name: "mount", pid: mountPID, dst: &memory.Mount},
	} {
		if process.pid <= 0 {
			continue
		}
		hwm, err := readProcStatusKiB(process.pid, "VmHWM")
		if err != nil {
			errors = append(errors, fmt.Sprintf("read %s VmHWM: %v", process.name, err))
			continue
		}
		process.dst.VmHWMBytes = hwm * 1024
		if process.name == "server" {
			memory.Server = &serverMemory
		}
	}
	return memory, errors
}

func readProcStatusKiB(pid int, key string) (uint64, error) {
	return readProcStatusKiBFrom("/proc", pid, key)
}

func readProcStatusKiBFrom(procRoot string, pid int, key string) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, err
	}
	prefix := key + ":"
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		fields := strings.Fields(line[len(prefix):])
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, fmt.Errorf("invalid %s value %q", key, line)
		}
		value, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("parse %s value %q: %w", key, line, err)
		}
		return value, nil
	}
	return 0, fmt.Errorf("%s not found", key)
}

func parseModes(value string) ([]string, error) {
	var modes []string
	seen := make(map[string]bool)
	for _, part := range strings.Split(value, ",") {
		mode := strings.TrimSpace(strings.ToLower(part))
		if mode != "upload" && mode != "download" {
			return nil, fmt.Errorf("invalid mode %q", part)
		}
		if !seen[mode] {
			modes = append(modes, mode)
			seen[mode] = true
		}
	}
	if len(modes) == 0 {
		return nil, errors.New("at least one mode is required")
	}
	return modes, nil
}

func parseBytes(value string) (int64, error) {
	trimmed := strings.ToUpper(strings.TrimSpace(value))
	multiplier := int64(1)
	for _, suffix := range []struct {
		suffix string
		factor int64
	}{{"TIB", 1 << 40}, {"GIB", 1 << 30}, {"MIB", 1 << 20}, {"KIB", 1 << 10}, {"TB", 1 << 40}, {"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(trimmed, suffix.suffix) {
			trimmed = strings.TrimSpace(strings.TrimSuffix(trimmed, suffix.suffix))
			multiplier = suffix.factor
			break
		}
	}
	base, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || base <= 0 || base > (1<<63-1)/multiplier {
		return 0, errors.New("invalid byte value")
	}
	return base * multiplier, nil
}

func sanitizedEndpoint(endpoint string) string {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return ""
	}
	candidate := endpoint
	shorthand := !strings.Contains(candidate, "://")
	if shorthand {
		candidate = "//" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil {
		return "<invalid endpoint>"
	}
	if parsed.User != nil {
		username := parsed.User.Username()
		if _, hasPassword := parsed.User.Password(); hasPassword {
			parsed.User = url.UserPassword(username, "REDACTED")
		}
	}
	value := parsed.String()
	if shorthand {
		value = strings.TrimPrefix(value, "//")
	}
	return value
}

func defaultWSFSBinary() string {
	for _, candidate := range []string{"../../build/output/wsfs-linux-amd64", "../../build/output/wsfs", "wsfs"} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "wsfs"
}

func defaultOutputDir() string {
	return filepath.Join("..", "..", "run", "perf", time.Now().Format("20060102T150405"))
}

func writeJSON(path string, value any) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}
