package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Workload is a long running scenario that needs more freedom than a case:
// several mounts of the same server, external tools, and a duration measured
// in minutes. Workloads are opt-in and never run as part of the default case
// suite.
type Workload interface {
	Name() string
	// MountCount is the number of independent client mounts to start.
	MountCount() int
	// Requires lists external executables that must be in PATH.
	Requires() []string
	// MountOptions tells the runner how to start the workload's mounts.
	MountOptions() MountOptions
	// Timeout bounds the whole workload.
	Timeout() time.Duration
	Run(ctx context.Context, env *WorkloadEnv) error
}

// WorkloadOptions carries the command line resources a workload may need.
type WorkloadOptions struct {
	SQLiteDuration time.Duration
	LuaSrcDir      string

	// PjdfstestDir points at a built pjdfstest tree: it must contain the
	// pjdfstest executable and the tests/ directory.
	PjdfstestDir string
	// PjdfstestAllowNonExt4 lets the pjdfstest workload run on a backing
	// store other than ext4. The results are not adjusted for the difference.
	PjdfstestAllowNonExt4 bool
}

// Mount is one client mount of the workload's server.
type Mount struct {
	Index   int
	Dir     string
	LogPath string
	// Stop asks the mount process to shut down gracefully.
	Stop func() error
}

// WorkloadEnv is the environment handed to a workload.
type WorkloadEnv struct {
	Name           string
	Root           string
	BackendDir     string
	LogsDir        string
	ServerLog      string
	Endpoint       string
	Mounts         []Mount
	SQLiteDuration time.Duration
	LuaSrcDir      string
	PjdfstestDir   string
	// PjdfstestAllowNonExt4 mirrors WorkloadOptions.PjdfstestAllowNonExt4.
	PjdfstestAllowNonExt4 bool
	// LogPath is the workload's own log, printed when it fails.
	LogPath string

	logMu sync.Mutex
	notes []string
}

// Note records a line for the workload report. Notes are printed for passing
// and failing runs alike.
func (e *WorkloadEnv) Note(format string, args ...any) {
	e.logMu.Lock()
	defer e.logMu.Unlock()
	e.notes = append(e.notes, fmt.Sprintf(format, args...))
}

// Logf appends one line to the workload log.
func (e *WorkloadEnv) Logf(format string, args ...any) {
	if e.LogPath == "" {
		return
	}
	e.logMu.Lock()
	defer e.logMu.Unlock()
	file, err := os.OpenFile(e.LogPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer file.Close()
	fmt.Fprintf(file, "%s %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}

// RunWorkload starts one server and w.MountCount() mounts, runs the workload,
// and tears everything down. Workloads always own their server.
func (r *Runner) RunWorkload(ctx context.Context, w Workload, opt WorkloadOptions) (res Result) {
	res = Result{Name: w.Name()}
	defer func() {
		if res.Err != nil {
			r.hadFailures = true
		}
	}()
	if !r.prepared {
		res.Err = errors.New("runner is not prepared")
		return
	}
	if r.cfg.Endpoint != "" {
		res.Err = errors.New("workloads start their own server; do not combine --workload with --endpoint")
		return
	}
	for _, tool := range w.Requires() {
		if _, err := exec.LookPath(tool); err != nil {
			res.Err = fmt.Errorf("workload %q requires %q in PATH", w.Name(), tool)
			return
		}
	}

	root, err := filepath.Abs(filepath.Join(r.cfg.WorkRoot, sanitizeName(w.Name())))
	if err != nil {
		res.Err = fmt.Errorf("resolve workload root: %w", err)
		return
	}
	_ = os.RemoveAll(root)
	for _, dir := range []string{root, filepath.Join(root, "backend"), filepath.Join(root, "logs")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			res.Err = fmt.Errorf("prepare workload dir: %w", err)
			return
		}
	}
	res.WorkDir = root

	base := &Env{
		CaseName:     w.Name(),
		CaseRoot:     root,
		BackendDir:   filepath.Join(root, "backend"),
		LogsDir:      filepath.Join(root, "logs"),
		ServerConfig: filepath.Join(root, "server.toml"),
		ServerLog:    filepath.Join(root, "logs", "server.log"),
		OwnServer:    true,
	}
	port, err := reserveTCPPort()
	if err != nil {
		res.Err = fmt.Errorf("reserve port: %w", err)
		return
	}
	base.Endpoint = fmt.Sprintf("wsfs://127.0.0.1:%d/", port)

	serverProc, err := r.startServer(base, port)
	if err != nil {
		res.Err = err
		return
	}

	var mountEnvs []*Env
	var mountProcs []*Process
	defer func() {
		teardownErr := r.teardownWorkload(mountEnvs, mountProcs, serverProc)
		if teardownErr != nil && res.Err == nil {
			res.Err = teardownErr
		}
		if res.Err == nil && !r.cfg.KeepWork {
			_ = os.RemoveAll(root)
		}
	}()

	if err := waitTCPReady(ctx, port, serverProc); err != nil {
		res.Err = fmt.Errorf("wait server ready: %w", err)
		return
	}

	mountCount := w.MountCount()
	if mountCount < 1 {
		mountCount = 1
	}
	mounts := make([]Mount, 0, mountCount)
	for i := 0; i < mountCount; i++ {
		env := *base
		env.MountRoot = filepath.Join(root, fmt.Sprintf("mount-%d", i))
		env.MountDir = env.MountRoot
		env.MountArg = env.MountRoot
		env.MountLog = filepath.Join(base.LogsDir, fmt.Sprintf("mount-%d.log", i))
		if err := os.MkdirAll(env.MountRoot, 0o755); err != nil {
			res.Err = fmt.Errorf("prepare mount dir %d: %w", i, err)
			return
		}
		proc, err := r.startMount(&env, w.MountOptions())
		if err != nil {
			res.Err = err
			return
		}
		mountProcs = append(mountProcs, proc)
		mountEnvs = append(mountEnvs, &env)
		if err := r.platform.WaitMountReady(ctx, &env, proc); err != nil {
			res.Err = fmt.Errorf("wait mount %d ready: %w", i, err)
			return
		}
		mounts = append(mounts, Mount{Index: i, Dir: env.MountRoot, LogPath: env.MountLog})
	}
	for i := range mounts {
		proc := mountProcs[i]
		mounts[i].Stop = func() error { return requestMountShutdown(proc) }
	}

	workloadEnv := &WorkloadEnv{
		Name:                  w.Name(),
		Root:                  root,
		BackendDir:            base.BackendDir,
		LogsDir:               base.LogsDir,
		ServerLog:             base.ServerLog,
		Endpoint:              base.Endpoint,
		Mounts:                mounts,
		SQLiteDuration:        opt.SQLiteDuration,
		LuaSrcDir:             opt.LuaSrcDir,
		PjdfstestDir:          opt.PjdfstestDir,
		PjdfstestAllowNonExt4: opt.PjdfstestAllowNonExt4,
		LogPath:               filepath.Join(base.LogsDir, "workload.log"),
	}
	res.Err = w.Run(ctx, workloadEnv)

	workloadEnv.logMu.Lock()
	res.Summary = append(res.Summary, workloadEnv.notes...)
	workloadEnv.logMu.Unlock()
	return
}

func (r *Runner) teardownWorkload(envs []*Env, procs []*Process, serverProc *Process) error {
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var errs []string
	for i := len(procs) - 1; i >= 0; i-- {
		if err := r.stopMountProcess(stopCtx, envs[i], procs[i]); err != nil && ExitErrorCode(err) != 0 {
			errs = append(errs, fmt.Sprintf("stop mount %d: %v", i, err))
		}
	}
	if serverProc != nil {
		if err := serverProc.Stop(stopCtx); err != nil && ExitErrorCode(err) != 0 {
			errs = append(errs, fmt.Sprintf("stop server: %v", err))
		}
	}
	if len(errs) != 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}
