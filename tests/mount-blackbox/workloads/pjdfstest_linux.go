//go:build linux

package workloads

// pjdfstest runs the POSIX system call conformance suite from
// github.com/pjd/pjdfstest against the mount.
//
// Only the unprivileged functional subset is run: each test file that chowns
// files or runs its helper with -u/-g needs root, so those files are skipped
// and counted. The suite's own filesystem detection reads `df -PT .`, and the
// tests run inside the FUSE mount, so pjdfstest always sees "FUSE.WSFS" and
// never the filesystem that backs the server storage. The workload therefore
// checks the backing directory itself and refuses to run unless it is ext4;
// pass --workload-pjdfstest-allow-non-ext4 to run on another filesystem
// anyway. That flag does not adjust any expectation, so its results are the
// operator's to interpret.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"wsfs-core-mount-blackbox/harness"
)

const pjdfstestMountSubdir = "pjdfstest"

// pjdfstestExpectedFailureDirs lists the test directories whose failures are
// known wsfs gaps: the protocol has no mknod command (mknod/mkfifo) and the
// test server leaves hard links disabled.
var pjdfstestExpectedFailureDirs = map[string]string{
	"mknod":  "wsfs has no mknod command, so mknod fails with ENOTSUP",
	"mkfifo": "wsfs has no mknod command, so mkfifo fails with ENOTSUP",
	"link":   "hard links are disabled on the test server (WSFS.EnableLink)",
}

// pjdfstestPathMaxReason is the cause shared by the path-length tests: they
// build a name close to PATH_MAX and expect the operation to succeed, but the
// server prepends its storage root to every path it hands to the host, so the
// host rejects the combined path with ENAMETOOLONG.
const pjdfstestPathMaxReason = "path reaches the host PATH_MAX once the server prepends its storage prefix"

// pjdfstestExpectedFailureFiles lists the single files whose failures have a
// known cause that is not tied to a whole directory.
var pjdfstestExpectedFailureFiles = map[string]string{
	"chmod/03.t":     pjdfstestPathMaxReason,
	"ftruncate/03.t": pjdfstestPathMaxReason,
	"mkdir/03.t":     pjdfstestPathMaxReason,
	"open/03.t":      pjdfstestPathMaxReason,
	"rename/02.t":    pjdfstestPathMaxReason,
	"rmdir/03.t":     pjdfstestPathMaxReason,
	"truncate/03.t":  pjdfstestPathMaxReason,
	"unlink/03.t":    pjdfstestPathMaxReason,
}

// pjdfstestFreeBSDDirs are the directories whose files exit immediately on a
// non-FreeBSD system. Running them would only add trivial passes.
var pjdfstestFreeBSDDirs = map[string]bool{
	"chflags":         true,
	"granular":        true,
	"posix_fallocate": true,
}

func init() {
	All = append(All, pjdfstestWorkload{})
}

type pjdfstestWorkload struct{}

func (pjdfstestWorkload) Name() string { return "pjdfstest" }
func (pjdfstestWorkload) MountCount() int {
	return 1
}
func (pjdfstestWorkload) MountOptions() harness.MountOptions { return harness.MountOptions{} }
func (pjdfstestWorkload) Requires() []string {
	return []string{"prove", "perl", "openssl", "sh"}
}
func (pjdfstestWorkload) Timeout() time.Duration { return 20 * time.Minute }

type pjdfstestResult struct {
	path     string
	dir      string
	passed   bool
	ok       int
	notOK    int
	todo     int
	duration time.Duration
	output   string
}

func (pjdfstestWorkload) Run(ctx context.Context, env *harness.WorkloadEnv) error {
	root, err := pjdfstestRoot(env.PjdfstestDir)
	if err != nil {
		return err
	}
	testsDir := filepath.Join(root, "tests")

	backendFS, err := filesystemOf(env.BackendDir)
	if err != nil {
		return fmt.Errorf("detect backing store filesystem: %w", err)
	}
	mountFS, err := filesystemOf(env.Mounts[0].Dir)
	if err != nil {
		mountFS = "unknown"
	}
	env.Note("backing store: %s (%s)", backendFS, env.BackendDir)
	env.Note("mount: %s at statfs; pjdfstest resolves it to FUSE.WSFS from the mount subtype", mountFS)
	if backendFS != "ext4" {
		if !env.PjdfstestAllowNonExt4 {
			return fmt.Errorf(
				"pjdfstest requires an ext4 backing store, found %s at %s; "+
					"pjdfstest sees the mount as FUSE.WSFS (statfs: %s), "+
					"so its filesystem-specific branches cannot see the backing store; "+
					"rerun with --workload-pjdfstest-allow-non-ext4 to run anyway",
				backendFS, env.BackendDir, mountFS)
		}
		env.Note("WARNING: running on %s because --workload-pjdfstest-allow-non-ext4 was given; "+
			"results are not adjusted for the filesystem", backendFS)
	}

	selected, skippedRoot, skippedOS, err := selectPjdfstestFiles(testsDir)
	if err != nil {
		return err
	}
	if len(selected) == 0 {
		return errors.New("pjdfstest: no runnable test file found")
	}
	total := len(selected) + skippedRoot + skippedOS
	env.Note("test files: %d selected of %d in %s", len(selected), total, testsDir)
	env.Note("skipped: %d need root (chown/-u/-g), %d are FreeBSD-only", skippedRoot, skippedOS)
	env.Note("known wsfs gaps treated as expected failures: mknod, mkfifo, link, PATH_MAX paths")

	workDir := filepath.Join(env.Mounts[0].Dir, pjdfstestMountSubdir)
	if err := os.RemoveAll(workDir); err != nil {
		return fmt.Errorf("clean pjdfstest work directory: %w", err)
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return fmt.Errorf("create pjdfstest work directory: %w", err)
	}
	env.Logf("working directory inside the mount: %s", workDir)

	start := time.Now()
	results := make([]pjdfstestResult, 0, len(selected))
	for _, path := range selected {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("pjdfstest cancelled: %w", err)
		}
		res := runPjdfstestFile(ctx, workDir, path)
		results = append(results, res)
		rel := pjdfstestRel(testsDir, path)
		status := "ok"
		if !res.passed {
			status = "fail"
		}
		env.Logf("%s %s (ok=%d not_ok=%d todo=%d, %s)",
			status, rel, res.ok, res.notOK, res.todo, res.duration.Round(time.Millisecond))
		if !res.passed {
			env.Logf("TAP for %s:\n%s", rel, tailBytes([]byte(res.output), 16384))
		}
	}

	var okCount, notOKCount, todoCount int
	var unexpected, expectedFailed, expectedPassed []string
	for _, res := range results {
		okCount += res.ok
		notOKCount += res.notOK
		todoCount += res.todo
		rel := pjdfstestRel(testsDir, res.path)
		reason, knownGap := pjdfstestExpectedFailureFiles[rel]
		if !knownGap {
			reason, knownGap = pjdfstestExpectedFailureDirs[res.dir]
		}
		switch {
		case knownGap && !res.passed:
			expectedFailed = append(expectedFailed, rel)
			env.Logf("expected failure %s: %s", rel, reason)
		case knownGap && res.passed:
			expectedPassed = append(expectedPassed, rel)
			env.Logf("expected failure %s passed: %s", rel, reason)
		case !res.passed:
			unexpected = append(unexpected, rel)
		}
	}

	env.Note("assertions: %d ok, %d not ok, %d todo", okCount, notOKCount, todoCount)
	env.Note("expected failures: %d", len(expectedFailed))
	if len(expectedPassed) != 0 {
		env.Note("expected failures that unexpectedly passed: %d (%s)",
			len(expectedPassed), strings.Join(limitStrings(expectedPassed, 5), ", "))
	}
	env.Note("unexpected failures: %d", len(unexpected))
	for i, rel := range unexpected {
		if i >= 10 {
			env.Note("  ... and %d more, see the workload log", len(unexpected)-i)
			break
		}
		env.Note("  FAIL %s", rel)
	}
	env.Note("duration: %s", time.Since(start).Round(time.Second))

	if len(unexpected) != 0 {
		return fmt.Errorf("pjdfstest: %d test file(s) failed unexpectedly: %s",
			len(unexpected), strings.Join(limitStrings(unexpected, 8), ", "))
	}

	if err := os.RemoveAll(workDir); err != nil {
		env.Note("warning: clean %s: %v", workDir, err)
	}
	return nil
}

// pjdfstestRoot validates a built pjdfstest tree and returns its absolute
// path. The tree must contain the helper executable and the tests directory;
// the test scripts locate the executable by walking up from their own path.
func pjdfstestRoot(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("pjdfstest workload requires --workload-resource-pjdfstest <dir>")
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolve pjdfstest directory: %w", err)
	}
	bin := filepath.Join(root, "pjdfstest")
	info, err := os.Stat(bin)
	if err != nil {
		return "", fmt.Errorf("pjdfstest executable %s: %w (build it with: autoreconf -ifs && ./configure && make)", bin, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("pjdfstest executable %s is not an executable file", bin)
	}
	tests := filepath.Join(root, "tests")
	info, err = os.Stat(tests)
	if err != nil {
		return "", fmt.Errorf("pjdfstest tests directory %s: %w", tests, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("pjdfstest tests path %s is not a directory", tests)
	}
	return root, nil
}

// selectPjdfstestFiles returns the test files that can run unprivileged. A
// file is root-only when it chowns or runs the helper with -u/-g; the helper
// needs CAP_SETUID/CAP_SETGID for those.
func selectPjdfstestFiles(testsDir string) (selected []string, skippedRoot, skippedOS int, err error) {
	files, err := filepath.Glob(filepath.Join(testsDir, "*", "*.t"))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("list pjdfstest tests: %w", err)
	}
	sort.Strings(files)
	for _, path := range files {
		dir := filepath.Base(filepath.Dir(path))
		if pjdfstestFreeBSDDirs[dir] {
			skippedOS++
			continue
		}
		rootOnly, err := pjdfstestNeedsRoot(path)
		if err != nil {
			return nil, 0, 0, err
		}
		if rootOnly {
			skippedRoot++
			continue
		}
		selected = append(selected, path)
	}
	return selected, skippedRoot, skippedOS, nil
}

func pjdfstestNeedsRoot(path string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read pjdfstest test %s: %w", path, err)
	}
	s := string(data)
	return strings.Contains(s, "chown") ||
		strings.Contains(s, " -u ") ||
		strings.Contains(s, " -g "), nil
}

func pjdfstestRel(testsDir, path string) string {
	rel, err := filepath.Rel(testsDir, path)
	if err != nil {
		return path
	}
	return rel
}

func runPjdfstestFile(ctx context.Context, dir, path string) pjdfstestResult {
	start := time.Now()
	// The scripts are shell, not Perl, and the upstream checkout stores them
	// without an execute bit, so name the interpreter explicitly.
	cmd := exec.CommandContext(ctx, "prove", "-v", "-e", "/bin/sh", path)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	res := pjdfstestResult{
		path:     path,
		dir:      filepath.Base(filepath.Dir(path)),
		passed:   err == nil,
		duration: time.Since(start),
		output:   out.String(),
	}
	res.ok, res.notOK, res.todo = tapCounts(res.output)
	return res
}

// tapCounts counts the assertions in one test file's TAP stream. A TODO
// failure is not a failure for TAP.
func tapCounts(output string) (ok, notOK, todo int) {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "not ok "):
			if strings.Contains(line, "# TODO") {
				todo++
			} else {
				notOK++
			}
		case strings.HasPrefix(line, "ok "):
			ok++
		}
	}
	return ok, notOK, todo
}

func limitStrings(values []string, limit int) []string {
	if len(values) <= limit {
		return values
	}
	return values[:limit]
}

// filesystemOf names the filesystem mounted at path.
func filesystemOf(path string) (string, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return "", err
	}
	return filesystemName(uint32(st.Type)), nil
}

func filesystemName(magic uint32) string {
	switch magic {
	case 0xef53: // ext2/ext3/ext4 share this magic
		return "ext4"
	case 0x9123683e:
		return "btrfs"
	case 0x01021994:
		return "tmpfs"
	case 0x65735546:
		return "fuse"
	case 0x58465342:
		return "xfs"
	case 0x2fc12fc1:
		return "zfs"
	case 0x794c7630:
		return "overlayfs"
	case 0x6969:
		return "nfs"
	default:
		return fmt.Sprintf("unknown(0x%x)", magic)
	}
}
