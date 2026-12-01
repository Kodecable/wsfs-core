//go:build linux

package cases

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The lock cases need several real processes: POSIX record locks belong to a
// process and OFD locks to an open file description, so the interesting
// ownership rules cannot be exercised inside a single process. The blackbox
// binary re-executes itself with lockActorEnv set and plays one scripted actor.

const lockActorEnv = "WSFS_LOCK_ACTOR"

const (
	lockOpNoop          = "noop"
	lockOpOpen          = "open"
	lockOpClose         = "close"
	lockOpGetlk         = "getlk"
	lockOpSetlk         = "setlk"
	lockOpSetlkw        = "setlkw"
	lockOpFlock         = "flock"
	lockOpSignal        = "signal"
	lockOpWait          = "wait"
	lockOpContendRecord = "contend_record"
	lockOpContendFlock  = "contend_flock"
	lockOpFlockProbe    = "flock_probe"
)

const (
	lockPollInterval = 20 * time.Millisecond
	lockWaitTimeout  = 10 * time.Second
)

type lockActorSpec struct {
	File       string          `json:"file"`
	BarrierDir string          `json:"barrier_dir,omitempty"`
	ResultDir  string          `json:"result_dir"`
	Steps      []lockActorStep `json:"steps"`
}

type lockActorStep struct {
	Op          string `json:"op"`
	Mode        string `json:"mode,omitempty"` // "posix" or "ofd"
	Type        string `json:"type,omitempty"` // "rd", "wr" or "un"
	Start       int64  `json:"start,omitempty"`
	Len         int64  `json:"len,omitempty"`
	Slot        int    `json:"slot,omitempty"`
	Blocking    bool   `json:"blocking,omitempty"`
	WaitRelease bool   `json:"wait_release,omitempty"`
	WaitFree    bool   `json:"wait_free,omitempty"`
	Count       int    `json:"count,omitempty"`
	Path        string `json:"path,omitempty"`
	ExpectBusy  bool   `json:"expect_busy,omitempty"`
}

type lockActorResult struct {
	Errno    string   `json:"errno"`
	Type     string   `json:"type,omitempty"`
	Start    int64    `json:"start,omitempty"`
	Len      int64    `json:"len,omitempty"`
	Pid      int      `json:"pid"`
	ActorPid int      `json:"actor_pid"`
	Ops      int      `json:"ops,omitempty"`
	Failures []string `json:"failures,omitempty"`
}

// RunLockActorFromEnv reports whether this process was started as a scripted
// lock actor and, if so, runs it.
func RunLockActorFromEnv() (bool, int) {
	specPath := os.Getenv(lockActorEnv)
	if specPath == "" {
		return false, 0
	}
	if err := runLockActor(specPath, os.Stdout); err != nil {
		fmt.Fprintln(os.Stdout, "lock actor:", err)
		return true, 1
	}
	return true, 0
}

func runLockActor(specPath string, logw io.Writer) error {
	raw, err := os.ReadFile(specPath)
	if err != nil {
		return err
	}
	var spec lockActorSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}

	fds := make(map[int]*os.File)
	defer func() {
		for _, f := range fds {
			if f != nil {
				_ = f.Close()
			}
		}
	}()

	for i, step := range spec.Steps {
		if spec.BarrierDir != "" {
			barrier := filepath.Join(spec.BarrierDir, fmt.Sprintf("step-%d", i))
			if err := waitLockPath(barrier, lockWaitTimeout); err != nil {
				return fmt.Errorf("step %d: %w", i, err)
			}
		}
		res := lockActorResult{ActorPid: os.Getpid()}
		if err := runLockActorStep(&res, fds, spec.File, step); err != nil {
			res.Errno = lockErrnoName(err)
		}
		if len(res.Failures) > 0 {
			fmt.Fprintf(logw, "step %d: %v\n", i, res.Failures)
		}
		if err := writeLockResult(spec.ResultDir, i, res); err != nil {
			return err
		}
	}
	return nil
}

func runLockActorStep(res *lockActorResult, fds map[int]*os.File, file string, step lockActorStep) error {
	slotFD := func() (int, error) {
		f := fds[step.Slot]
		if f == nil {
			return -1, syscall.EBADF
		}
		return int(f.Fd()), nil
	}

	switch step.Op {
	case "", lockOpNoop:
		return nil
	case lockOpOpen:
		f, err := os.OpenFile(file, os.O_RDWR, 0)
		if err != nil {
			return err
		}
		fds[step.Slot] = f
		return nil
	case lockOpClose:
		f := fds[step.Slot]
		if f == nil {
			return syscall.EBADF
		}
		fds[step.Slot] = nil
		return f.Close()
	case lockOpSignal:
		return os.WriteFile(step.Path, []byte("1"), 0o644)
	case lockOpWait:
		return waitLockPath(step.Path, lockWaitTimeout)
	case lockOpGetlk:
		fd, err := slotFD()
		if err != nil {
			return err
		}
		return lockActorGetlk(res, fd, step)
	case lockOpSetlk, lockOpSetlkw:
		fd, err := slotFD()
		if err != nil {
			return err
		}
		return lockActorSetlk(fd, step)
	case lockOpFlock:
		fd, err := slotFD()
		if err != nil {
			return err
		}
		return lockActorFlock(fd, step)
	case lockOpContendRecord:
		fd, err := slotFD()
		if err != nil {
			return err
		}
		return lockActorContendRecord(fd, step, res)
	case lockOpContendFlock:
		fd, err := slotFD()
		if err != nil {
			return err
		}
		return lockActorContendFlock(fd, step, res)
	case lockOpFlockProbe:
		fd, err := slotFD()
		if err != nil {
			return err
		}
		return lockActorFlockProbe(fd, step, res)
	default:
		return fmt.Errorf("unknown lock actor operation %q", step.Op)
	}
}

func lockActorFlockT(step lockActorStep) unix.Flock_t {
	var typ int16
	switch step.Type {
	case "rd":
		typ = unix.F_RDLCK
	case "wr":
		typ = unix.F_WRLCK
	default:
		typ = unix.F_UNLCK
	}
	return unix.Flock_t{Type: typ, Whence: unix.SEEK_SET, Start: step.Start, Len: step.Len}
}

func lockActorGetlk(res *lockActorResult, fd int, step lockActorStep) error {
	deadline := time.Now().Add(lockWaitTimeout)
	for {
		fl := lockActorFlockT(step)
		cmd := unix.F_GETLK
		if step.Mode == "ofd" {
			cmd = unix.F_OFD_GETLK
		}
		if err := unix.FcntlFlock(uintptr(fd), cmd, &fl); err != nil {
			return err
		}
		if fl.Type == unix.F_UNLCK {
			res.Type = "un"
			res.Start = 0
			res.Len = 0
			res.Pid = 0
			return nil
		}
		res.Type = lockTypeName(fl.Type)
		res.Start = fl.Start
		res.Len = fl.Len
		res.Pid = int(fl.Pid)
		if !step.WaitRelease || time.Now().After(deadline) {
			return nil
		}
		time.Sleep(lockPollInterval)
	}
}

func lockActorSetlk(fd int, step lockActorStep) error {
	cmd := unix.F_SETLK
	if step.Op == lockOpSetlkw {
		cmd = unix.F_SETLKW
	}
	if step.Mode == "ofd" {
		if step.Op == lockOpSetlkw {
			cmd = unix.F_OFD_SETLKW
		} else {
			cmd = unix.F_OFD_SETLK
		}
	}

	deadline := time.Now().Add(lockWaitTimeout)
	for {
		fl := lockActorFlockT(step)
		err := unix.FcntlFlock(uintptr(fd), cmd, &fl)
		if err == nil {
			return nil
		}
		if !step.WaitFree || time.Now().After(deadline) {
			return err
		}
		time.Sleep(lockPollInterval)
	}
}

func lockActorFlock(fd int, step lockActorStep) error {
	var how int
	switch step.Type {
	case "rd":
		how = unix.LOCK_SH
	case "wr":
		how = unix.LOCK_EX
	default:
		how = unix.LOCK_UN
	}
	if !step.Blocking {
		how |= unix.LOCK_NB
	}

	deadline := time.Now().Add(lockWaitTimeout)
	for {
		err := unix.Flock(fd, how)
		if err == nil {
			return nil
		}
		if !step.WaitFree || time.Now().After(deadline) {
			return err
		}
		time.Sleep(lockPollInterval)
	}
}

func lockActorContendRecord(fd int, step lockActorStep, res *lockActorResult) error {
	for i := 0; i < step.Count; i++ {
		lockCmd, unlockCmd := unix.F_SETLKW, unix.F_SETLK
		if i%2 == 1 {
			lockCmd, unlockCmd = unix.F_OFD_SETLKW, unix.F_OFD_SETLK
		}
		lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: unix.SEEK_SET, Start: step.Start, Len: step.Len}
		if err := unix.FcntlFlock(uintptr(fd), lockCmd, &lock); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: lock: %v", i, err))
			return nil
		}
		if err := lockBumpCounter(fd); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: counter: %v", i, err))
		}
		unlock := unix.Flock_t{Type: unix.F_UNLCK, Whence: unix.SEEK_SET, Start: step.Start, Len: step.Len}
		if err := unix.FcntlFlock(uintptr(fd), unlockCmd, &unlock); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: unlock: %v", i, err))
			return nil
		}
		res.Ops++
	}
	return nil
}

func lockActorContendFlock(fd int, step lockActorStep, res *lockActorResult) error {
	for i := 0; i < step.Count; i++ {
		if err := unix.Flock(fd, unix.LOCK_EX); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: flock: %v", i, err))
			return nil
		}
		if err := lockBumpCounter(fd); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: counter: %v", i, err))
		}
		if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: unlock: %v", i, err))
			return nil
		}
		res.Ops++
	}
	return nil
}

func lockActorFlockProbe(fd int, step lockActorStep, res *lockActorResult) error {
	for i := 0; i < step.Count; i++ {
		err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		if step.ExpectBusy {
			if err == nil {
				res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: flock succeeded while held elsewhere", i))
				_ = unix.Flock(fd, unix.LOCK_UN)
			} else if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EWOULDBLOCK) {
				res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: flock: %v", i, err))
			}
			continue
		}
		if err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: flock: %v", i, err))
			continue
		}
		if err := unix.Flock(fd, unix.LOCK_UN); err != nil {
			res.Failures = append(res.Failures, fmt.Sprintf("iteration %d: unlock: %v", i, err))
		}
	}
	return nil
}

// lockBumpCounter increments the 8 byte hexadecimal counter at offset 0. The
// actor must hold the lock that covers the counter.
func lockBumpCounter(fd int) error {
	var buf [8]byte
	if _, err := unix.Pread(fd, buf[:], 0); err != nil {
		return err
	}
	n, err := strconv.ParseUint(string(buf[:]), 16, 64)
	if err != nil {
		return err
	}
	copy(buf[:], fmt.Sprintf("%08x", n+1))
	_, err = unix.Pwrite(fd, buf[:], 0)
	return err
}

func lockTypeName(typ int16) string {
	switch typ {
	case unix.F_RDLCK:
		return "rd"
	case unix.F_WRLCK:
		return "wr"
	default:
		return "un"
	}
}

func lockErrnoName(err error) string {
	switch {
	case errors.Is(err, syscall.EAGAIN), errors.Is(err, syscall.EWOULDBLOCK):
		return "EAGAIN"
	case errors.Is(err, syscall.EACCES):
		return "EACCES"
	case errors.Is(err, syscall.EINVAL):
		return "EINVAL"
	case errors.Is(err, syscall.EBADF):
		return "EBADF"
	case errors.Is(err, syscall.ENOTSUP):
		return "ENOTSUP"
	case errors.Is(err, syscall.ENOENT):
		return "ENOENT"
	}
	return err.Error()
}

func waitLockPath(path string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timeout waiting for %s", path)
		}
		time.Sleep(time.Millisecond)
	}
}

func writeLockResult(dir string, step int, res lockActorResult) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, fmt.Sprintf("result-%d.json", step))
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
