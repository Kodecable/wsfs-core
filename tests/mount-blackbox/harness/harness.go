package harness

import (
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const testXAttrPrefix = "user.wsfs_test."

type Config struct {
	WsfsBin      string // Default for both roles.
	ServerBin    string
	ClientBin    string
	WorkRoot     string
	Endpoint     string
	EndpointRoot string
	Advanced     bool
	SudoPath     string
	KeepWork     bool
}

// CacheMode selects how a case or workload configures the mount's caches.
type CacheMode int

const (
	// MountCacheOff disables the metadata caches and keeps the kernel page
	// cache. It is the default of a mount started without cache options and
	// the mode the case suite used before the modes were selectable.
	MountCacheOff CacheMode = iota
	// MountCacheDefault uses the mount defaults: metadata is cached for
	// --struct-timeout seconds (60 by default) and file data stays in the page
	// cache for the lifetime of an open.
	MountCacheDefault
	// MountCacheNone disables both layers: metadata caching and the page cache
	// (--no-cache, Linux only).
	MountCacheNone
)

// MountOptions carries the mount client options a case or workload needs.
type MountOptions struct {
	CacheMode CacheMode
}

type Case interface {
	Name() string
	// MountOptions tells the runner how to start this case's mount client.
	MountOptions() MountOptions
	RequiresAdvanced() bool
	Setup(context.Context, *Env) error
	Run(ctx context.Context, env *Env) error
	Verify(context.Context, *Env) error
	VerifyStorage(context.Context, *Env) error
}

type Env struct {
	CaseName     string
	CaseRoot     string
	BackendDir   string
	MountRoot    string
	MountDir     string
	MountArg     string
	LogsDir      string
	ServerConfig string
	ServerLog    string
	MountLog     string
	Endpoint     string
	OwnServer    bool
	BreakConn    func() error
	StopMount    func() error
}

type Result struct {
	Name    string
	WorkDir string
	Err     error
	// Summary carries workload-provided details for the report.
	Summary []string
}

type Runner struct {
	cfg         Config
	platform    Platform
	storage     advancedStorage
	advancedDir string
	prepared    bool
	hadFailures bool
}

func NewRunner(cfg Config) (*Runner, error) {
	if cfg.ServerBin == "" {
		cfg.ServerBin = cfg.WsfsBin
	}
	if cfg.ClientBin == "" {
		cfg.ClientBin = cfg.WsfsBin
	}
	if cfg.ClientBin == "" {
		return nil, errors.New("wsfs client binary path is required")
	}
	if cfg.Endpoint == "" && cfg.ServerBin == "" {
		return nil, errors.New("wsfs server binary path is required")
	}
	if cfg.WorkRoot == "" {
		return nil, errors.New("work root is required")
	}
	if cfg.Endpoint != "" {
		if cfg.Advanced {
			return nil, errors.New("--advanced cannot be used with --endpoint")
		}
		if cfg.EndpointRoot == "" {
			endpointRoot, err := generatedEndpointRoot()
			if err != nil {
				return nil, err
			}
			cfg.EndpointRoot = endpointRoot
		} else {
			endpointRoot, err := cleanRelativeDir(cfg.EndpointRoot)
			if err != nil {
				return nil, fmt.Errorf("endpoint work root: %w", err)
			}
			cfg.EndpointRoot = endpointRoot
		}
	} else if cfg.EndpointRoot != "" {
		return nil, errors.New("--endpoint-work-root requires --endpoint")
	}
	if cfg.Advanced && cfg.SudoPath == "" {
		return nil, errors.New("sudo path is required with --advanced")
	}
	absWorkRoot, err := filepath.Abs(cfg.WorkRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve work root: %w", err)
	}
	cfg.WorkRoot = absWorkRoot
	if err := os.MkdirAll(cfg.WorkRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create work root: %w", err)
	}
	platform, err := NewPlatform(cfg)
	if err != nil {
		return nil, err
	}
	runner := &Runner{cfg: cfg, platform: platform}
	if cfg.Advanced {
		storage, err := newAdvancedStorage(cfg.WorkRoot, cfg.SudoPath)
		if err != nil {
			return nil, err
		}
		runner.storage = storage
		runner.advancedDir = storage.ArtifactDir()
	}
	return runner, nil
}

func (r *Runner) Prepare() error {
	if r.prepared {
		return nil
	}
	if r.storage != nil {
		if err := r.storage.Prepare(); err != nil {
			r.hadFailures = true
			return fmt.Errorf("prepare advanced storage: %w", err)
		}
	}
	r.prepared = true
	return nil
}

func (r *Runner) Close() error {
	if r.storage == nil {
		return nil
	}
	err := r.storage.Close(r.cfg.KeepWork || r.hadFailures)
	if err != nil {
		return err
	}
	r.storage = nil
	return nil
}

func (r *Runner) AdvancedArtifactDir() string {
	return r.advancedDir
}

func (r *Runner) RunCase(ctx context.Context, c Case) (res Result) {
	res = Result{Name: c.Name()}
	defer func() {
		if res.Err != nil {
			r.hadFailures = true
		}
	}()
	if !r.prepared {
		res.Err = errors.New("runner is not prepared")
		return res
	}
	if c.RequiresAdvanced() && !r.cfg.Advanced {
		res.Err = errors.New("case requires advanced storage")
		return res
	}

	caseRoot := filepath.Join(r.cfg.WorkRoot, sanitizeName(c.Name()))
	absCaseRoot, err := filepath.Abs(caseRoot)
	if err != nil {
		res.Err = fmt.Errorf("resolve case root: %w", err)
		return res
	}
	caseRoot = absCaseRoot
	_ = os.RemoveAll(caseRoot)
	if err := os.MkdirAll(caseRoot, 0o755); err != nil {
		res.Err = fmt.Errorf("prepare case root: %w", err)
		return res
	}
	res.WorkDir = caseRoot

	backendDir := filepath.Join(caseRoot, "backend")
	if r.storage != nil {
		backendDir, err = r.storage.CaseDir(sanitizeName(c.Name()))
		if err != nil {
			res.Err = fmt.Errorf("prepare advanced backend: %w", err)
			return res
		}
	}

	env := &Env{
		CaseName:     c.Name(),
		CaseRoot:     caseRoot,
		BackendDir:   backendDir,
		LogsDir:      filepath.Join(caseRoot, "logs"),
		ServerConfig: filepath.Join(caseRoot, "server.toml"),
		ServerLog:    filepath.Join(caseRoot, "logs", "server.log"),
		MountLog:     filepath.Join(caseRoot, "logs", "mount.log"),
		OwnServer:    r.cfg.Endpoint == "",
	}
	if r.cfg.Endpoint != "" {
		env.Endpoint = r.cfg.Endpoint
	}
	requiredDirs := []string{env.LogsDir}
	if r.cfg.Endpoint == "" {
		requiredDirs = append(requiredDirs, env.BackendDir)
	}
	for _, dir := range requiredDirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			res.Err = fmt.Errorf("prepare work dir: %w", err)
			return res
		}
	}
	if err := r.platform.PrepareEnv(env); err != nil {
		res.Err = fmt.Errorf("prepare mount env: %w", err)
		return res
	}

	var serverProc *Process
	var proxy *tcpProxy
	if r.cfg.Endpoint == "" {
		port, err := reserveTCPPort()
		if err != nil {
			res.Err = fmt.Errorf("reserve port: %w", err)
			return res
		}
		env.Endpoint = fmt.Sprintf("wsfs://127.0.0.1:%d/", port)

		serverProc, err = r.startServer(env, port)
		if err != nil {
			res.Err = err
			return res
		}

		if err := waitTCPReady(ctx, port, serverProc); err != nil {
			res.Err = fmt.Errorf("wait server ready: %w", err)
			return res
		}
	}

	proxy, env.Endpoint, err = startTCPProxy(env.Endpoint)
	if err != nil {
		if !IsSkip(err) {
			res.Err = err
			return res
		}
		proxy = nil
	}
	if proxy != nil {
		env.BreakConn = proxy.CloseActiveConnections
	}

	var mountProc *Process
	defer func() {
		if res.Err == nil && r.cfg.Endpoint != "" && !r.cfg.KeepWork {
			if err := removeMountDir(env.MountDir); err != nil {
				res.Err = fmt.Errorf("clean endpoint work root: %w", err)
			}
		}
		if cleanupErr := r.cleanup(env, mountProc, serverProc, proxy); cleanupErr != nil && res.Err == nil {
			res.Err = cleanupErr
		}
		if res.Err == nil && !r.cfg.KeepWork {
			_ = os.RemoveAll(caseRoot)
		}
	}()

	mountProc, err = r.startMount(env, c.MountOptions())
	if err != nil {
		res.Err = err
		return res
	}
	env.StopMount = func() error {
		if mountProc == nil {
			return nil
		}
		return requestMountShutdown(mountProc)
	}

	if err := r.platform.WaitMountReady(ctx, env, mountProc); err != nil {
		res.Err = fmt.Errorf("wait mount ready: %w", err)
		return res
	}

	if err := r.prepareMountDir(env); err != nil {
		res.Err = fmt.Errorf("prepare mount test dir: %w", err)
		return res
	}
	if err := c.Setup(ctx, env); err != nil {
		res.Err = fmt.Errorf("setup case: %w", err)
		return res
	}
	if err := c.Run(ctx, env); err != nil {
		res.Err = fmt.Errorf("run case: %w", err)
		return res
	}
	if err := c.Verify(ctx, env); err != nil {
		res.Err = fmt.Errorf("verify case: %w", err)
		return res
	}
	if r.verifyStorage() {
		if err := c.VerifyStorage(ctx, env); err != nil {
			res.Err = fmt.Errorf("verify storage: %w", err)
			return res
		}
	}
	return res
}

func cleanRelativeDir(dir string) (string, error) {
	clean := filepath.Clean(dir)
	if clean == "." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean == ".." {
		return "", fmt.Errorf("directory must be a relative child path, got %q", dir)
	}
	return clean, nil
}

func generatedEndpointRoot() (string, error) {
	buf := make([]byte, 8)
	if _, err := cryptorand.Read(buf); err != nil {
		return "", fmt.Errorf("generate endpoint work root: %w", err)
	}
	return filepath.Join(".wsfs-blackbox", "run-"+hex.EncodeToString(buf)), nil
}

func (r *Runner) verifyStorage() bool {
	return r.cfg.Endpoint == ""
}

func (r *Runner) prepareMountDir(env *Env) error {
	if r.cfg.Endpoint != "" {
		mountDir := filepath.Join(env.MountRoot, r.cfg.EndpointRoot)
		if err := resetMountDir(mountDir); err != nil {
			return err
		}
		env.MountDir = mountDir
		return nil
	}

	env.MountDir = env.MountRoot
	entries, err := os.ReadDir(env.MountDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		path := filepath.Join(env.MountDir, entry.Name())
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("remove mount root entry %q: %w", entry.Name(), err)
		}
		if err := assertRemoved(path); err != nil {
			return fmt.Errorf("remove mount root entry %q: %w", entry.Name(), err)
		}
	}
	if err := assertEmptyDir(env.MountDir); err != nil {
		return fmt.Errorf("clean mount root: %w", err)
	}
	return nil
}

func resetMountDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove mount test dir %q: %w", dir, err)
	}
	if err := assertRemoved(dir); err != nil {
		return fmt.Errorf("remove mount test dir %q: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create mount test dir %q: %w", dir, err)
	}
	return assertEmptyDir(dir)
}

func removeMountDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove mount test dir %q: %w", dir, err)
	}
	return assertRemoved(dir)
}

func assertRemoved(path string) error {
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	names, readErr := SortedNames(path)
	if readErr != nil {
		return fmt.Errorf("path still exists; unable to list residual entries: %w", readErr)
	}
	return fmt.Errorf("path still exists with residual entries: %s", formatNames(names))
}

func assertEmptyDir(dir string) error {
	names, err := SortedNames(dir)
	if err != nil {
		return err
	}
	if len(names) != 0 {
		return fmt.Errorf("directory is not empty after cleanup: %s", formatNames(names))
	}
	return nil
}

func formatNames(names []string) string {
	const maxNames = 20
	if len(names) <= maxNames {
		return fmt.Sprintf("%v", names)
	}
	return fmt.Sprintf("%v ... (%d total)", names[:maxNames], len(names))
}

func (r *Runner) cleanup(env *Env, mountProc, serverProc *Process, proxy *tcpProxy) error {
	var errs []string

	stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if mountProc != nil {
		if err := r.stopMountProcess(stopCtx, env, mountProc); err != nil && ExitErrorCode(err) != 0 {
			errs = append(errs, fmt.Sprintf("stop mount: %v", err))
		}
	}
	if serverProc != nil {
		if err := serverProc.Stop(stopCtx); err != nil && ExitErrorCode(err) != 0 {
			errs = append(errs, fmt.Sprintf("stop server: %v", err))
		}
	}
	if proxy != nil {
		if err := proxy.Close(); err != nil {
			errs = append(errs, fmt.Sprintf("stop proxy: %v", err))
		}
	}

	if len(errs) != 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

func (r *Runner) stopMountProcess(ctx context.Context, env *Env, mountProc *Process) error {
	if mountProc == nil || mountProc.Cmd == nil || mountProc.Cmd.Process == nil {
		return nil
	}
	if mountProc.Exited() {
		return mountProc.WaitErr()
	}

	if err := requestMountShutdown(mountProc); err != nil {
		if killErr := r.forceStopMount(env, mountProc); killErr != nil {
			return errors.Join(err, killErr)
		}
		return err
	}

	select {
	case <-mountProc.done:
		return mountProc.waitErr
	case <-ctx.Done():
		return r.forceStopMount(env, mountProc)
	}
}

func (r *Runner) forceStopMount(env *Env, proc *Process) error {
	var errs []string
	if err := r.platform.Unmount(env); err != nil {
		errs = append(errs, fmt.Sprintf("unmount: %v", err))
	}
	if !proc.Exited() {
		select {
		case <-proc.done:
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err := proc.Signal(os.Kill); err != nil && !proc.Exited() {
		errs = append(errs, fmt.Sprintf("kill: %v", err))
	}
	if err := proc.WaitErr(); err != nil && ExitErrorCode(err) != 0 {
		errs = append(errs, fmt.Sprintf("wait: %v", err))
	}
	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "; "))
}

func (r *Runner) startServer(env *Env, port int) (*Process, error) {
	if err := writeServerConfig(env.ServerConfig, env.BackendDir, port, r.cfg.Advanced); err != nil {
		return nil, fmt.Errorf("write server config: %w", err)
	}

	cmd := exec.Command(
		r.cfg.ServerBin,
		"serve",
		"--config", env.ServerConfig,
		"--level", "debug",
		"--no-log-color",
	)
	return StartProcess("server", env.ServerLog, cmd)
}

func writeServerConfig(path, storagePath string, port int, allowTestXAttr bool) error {
	xattrPrefixes := ""
	if allowTestXAttr {
		xattrPrefixes = strconv.Quote(testXAttrPrefix)
	}
	content := fmt.Sprintf(`[Listener]
Network = "tcp"
Address = "127.0.0.1:%d"

[WSFS]
Enable = true
AllowedXAttrPrefix = [%s]

[Anonymous]
Enable = true
ReadOnly = false
Storage = "main"

[[Storages]]
Id = "main"
Path = %s
`, port, xattrPrefixes, strconv.Quote(storagePath))

	return os.WriteFile(path, []byte(content), 0o644)
}

func (r *Runner) startMount(env *Env, opt MountOptions) (*Process, error) {
	args := []string{"mount"}
	switch opt.CacheMode {
	case MountCacheDefault:
		// Use the mount defaults.
	case MountCacheNone:
		args = append(args, "--no-cache")
	default:
		// The case suite has always run with the metadata caches off.
		args = append(args, "--struct-timeout", "0")
	}
	if r.cfg.Advanced {
		args = append(args, "--xattr-prefix", testXAttrPrefix)
	}
	args = append(args, "--level", "debug", "--no-log-color", env.Endpoint, env.MountArg)
	cmd := exec.Command(r.cfg.ClientBin, args...)
	prepareMountCommand(cmd)
	return StartProcess("mount", env.MountLog, cmd)
}

func reserveTCPPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func waitTCPReady(ctx context.Context, port int, proc *Process) error {
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		if proc.Exited() {
			return fmt.Errorf("server exited before ready, code=%d", ExitErrorCode(proc.WaitErr()))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func sanitizeName(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, " ", "_")
	return name
}

func SortedNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	return names, nil
}

func StatSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func ReadAt(path string, offset int64, size int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	buf := make([]byte, size)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}
