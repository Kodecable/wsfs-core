//go:build linux

package cases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"wsfs-core-mount-blackbox/harness"
)

func init() {
	cases = append(cases,
		testCase{name: "lock_mixed_matrix", advanced: true, run: lockMixedMatrix},
		testCase{name: "lock_mixed_contention", advanced: true, run: lockMixedContention},
	)
}

// lockExpect describes the result an actor must report for one step.
type lockExpect struct {
	errno   string
	typ     string
	start   int64
	length  int64
	pidFrom string // the reported l_pid must equal this actor's pid
}

// lockPlanStep is one global barrier step of the deterministic matrix.
type lockPlanStep struct {
	steps     map[string]lockActorStep
	wants     map[string]lockExpect
	exitAfter []string
}

func (p lockPlanStep) actors() []string {
	names := make([]string, 0, len(p.steps))
	for name := range p.steps {
		names = append(names, name)
	}
	return names
}

func lockOpen() lockActorStep {
	return lockActorStep{Op: lockOpOpen, Slot: 0}
}

func lockSetlk(mode, typ string, start, length int64) lockActorStep {
	return lockActorStep{Op: lockOpSetlk, Mode: mode, Type: typ, Start: start, Len: length, Slot: 0}
}

func lockGetlk(mode, typ string, start, length int64, waitRelease bool) lockActorStep {
	return lockActorStep{Op: lockOpGetlk, Mode: mode, Type: typ, Start: start, Len: length, Slot: 0, WaitRelease: waitRelease}
}

func lockFlock(typ string, blocking, waitFree bool) lockActorStep {
	return lockActorStep{Op: lockOpFlock, Type: typ, Slot: 0, Blocking: blocking, WaitFree: waitFree}
}

func lockMixedMatrix(_ context.Context, env *harness.Env) error {
	target := filepath.Join(env.MountDir, "lock-matrix.txt")
	if err := os.WriteFile(target, []byte("lock matrix target"), 0o644); err != nil {
		return err
	}
	return runLockMatrix(target, filepath.Join(env.CaseRoot, "locks"))
}

// runLockMatrix is the deterministic conflict matrix. It only depends on the
// path of the lock target, so the same plan runs against a plain local file in
// a unit test and against the mount in the blackbox case.
func runLockMatrix(target, dir string) error {
	barrierDir := filepath.Join(dir, "barrier")
	resultsDir := filepath.Join(dir, "results")
	for _, d := range []string{barrierDir, resultsDir, filepath.Join(dir, "logs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	plan := []lockPlanStep{
		// 0: all processes open the file.
		{
			steps: map[string]lockActorStep{"A": lockOpen(), "B": lockOpen(), "C": lockOpen(), "D": lockOpen()},
			wants: map[string]lockExpect{"A": {}, "B": {}, "C": {}, "D": {}},
		},
		// 1: A takes a POSIX write lock.
		{
			steps: map[string]lockActorStep{"A": lockSetlk("posix", "wr", 0, 10)},
			wants: map[string]lockExpect{"A": {}},
		},
		// 2: B sees A's lock and its pid.
		{
			steps: map[string]lockActorStep{"B": lockGetlk("posix", "wr", 0, 10, false)},
			wants: map[string]lockExpect{"B": {typ: "wr", start: 0, length: 10, pidFrom: "A"}},
		},
		// 3: B cannot take the same POSIX range.
		{
			steps: map[string]lockActorStep{"B": lockSetlk("posix", "wr", 0, 10)},
			wants: map[string]lockExpect{"B": {errno: "EAGAIN"}},
		},
		// 4: an OFD lock conflicts with the POSIX lock of another process.
		{
			steps: map[string]lockActorStep{"C": lockSetlk("ofd", "wr", 0, 10)},
			wants: map[string]lockExpect{"C": {errno: "EAGAIN"}},
		},
		// 5: A does not see its own lock.
		{
			steps: map[string]lockActorStep{"A": lockGetlk("posix", "wr", 0, 10, false)},
			wants: map[string]lockExpect{"A": {typ: "un"}},
		},
		// 6: B takes a flock.
		{
			steps: map[string]lockActorStep{"B": lockFlock("wr", false, false)},
			wants: map[string]lockExpect{"B": {}},
		},
		// 7: another process cannot take the flock.
		{
			steps: map[string]lockActorStep{"C": lockFlock("wr", false, false)},
			wants: map[string]lockExpect{"C": {errno: "EAGAIN"}},
		},
		// 8: A takes a second, disjoint record range.
		{
			steps: map[string]lockActorStep{"A": lockSetlk("posix", "wr", 20, 10)},
			wants: map[string]lockExpect{"A": {}},
		},
		// 9: closing A's only descriptor releases all of A's record locks.
		{
			steps: map[string]lockActorStep{"A": {Op: lockOpClose, Slot: 0}},
			wants: map[string]lockExpect{"A": {}},
		},
		// 10: C can now take the OFD lock.
		{
			steps: map[string]lockActorStep{"C": lockSetlk("ofd", "wr", 0, 10)},
			wants: map[string]lockExpect{"C": {}},
		},
		// 11: B releases its flock.
		{
			steps: map[string]lockActorStep{"B": lockFlock("un", false, false)},
			wants: map[string]lockExpect{"B": {}},
		},
		// 12: B takes it again.
		{
			steps: map[string]lockActorStep{"B": lockFlock("wr", false, false)},
			wants: map[string]lockExpect{"B": {}},
		},
		// 13: C keeps its OFD lock until it exits.
		{
			steps:     map[string]lockActorStep{"C": {Op: lockOpNoop}},
			wants:     map[string]lockExpect{"C": {}},
			exitAfter: []string{"C"},
		},
		// 14: the OFD lock is gone once C is gone.
		{
			steps: map[string]lockActorStep{"D": lockGetlk("posix", "wr", 0, 10, true)},
			wants: map[string]lockExpect{"D": {typ: "un"}},
		},
		// 15: the second record range is gone with A.
		{
			steps: map[string]lockActorStep{"D": lockGetlk("posix", "wr", 20, 10, true)},
			wants: map[string]lockExpect{"D": {typ: "un"}},
		},
		// 16: B keeps its flock until it exits.
		{
			steps:     map[string]lockActorStep{"B": {Op: lockOpNoop}},
			wants:     map[string]lockExpect{"B": {}},
			exitAfter: []string{"B"},
		},
		// 17: the flock is released when B exits.
		{
			steps: map[string]lockActorStep{"D": lockFlock("wr", false, true)},
			wants: map[string]lockExpect{"D": {}},
		},
	}

	liveUntil := map[string]int{"A": 9, "B": 16, "C": 13, "D": 17}
	procs := make(map[string]*lockProc)
	for _, name := range []string{"A", "B", "C", "D"} {
		last := liveUntil[name]
		steps := make([]lockActorStep, 0, last+1)
		for i := 0; i <= last; i++ {
			step, ok := plan[i].steps[name]
			if !ok {
				step = lockActorStep{Op: lockOpNoop}
			}
			steps = append(steps, step)
		}
		proc, err := startLockProc(dir, name, lockActorSpec{
			File:       target,
			BarrierDir: barrierDir,
			ResultDir:  filepath.Join(resultsDir, name),
			Steps:      steps,
		})
		if err != nil {
			return err
		}
		procs[name] = proc
	}
	defer func() {
		for _, proc := range procs {
			proc.kill()
		}
	}()

	pids := make(map[string]int)
	for i, step := range plan {
		if err := os.WriteFile(filepath.Join(barrierDir, fmt.Sprintf("step-%d", i)), []byte("1"), 0o644); err != nil {
			return err
		}
		for _, name := range step.actors() {
			res, err := waitLockResult(resultsDir, name, i, 20*time.Second)
			if err != nil {
				return err
			}
			pids[name] = res.ActorPid
			want := step.wants[name]
			if err := checkLockResult(name, i, res, want, pids); err != nil {
				return err
			}
		}
		for _, name := range step.exitAfter {
			if err := procs[name].wait(20 * time.Second); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkLockResult(name string, step int, res lockActorResult, want lockExpect, pids map[string]int) error {
	if want.errno != res.Errno {
		return fmt.Errorf("actor %s step %d: errno = %q, want %q", name, step, res.Errno, want.errno)
	}
	if want.typ != "" && want.typ != res.Type {
		return fmt.Errorf("actor %s step %d: lock type = %q, want %q", name, step, res.Type, want.typ)
	}
	if want.typ != "" && res.Type != "un" {
		if want.start != res.Start || want.length != res.Len {
			return fmt.Errorf("actor %s step %d: range = [%d,+%d), want [%d,+%d)", name, step, res.Start, res.Len, want.start, want.length)
		}
	}
	if want.pidFrom != "" {
		wantPid, ok := pids[want.pidFrom]
		if !ok {
			return fmt.Errorf("actor %s step %d: pid of actor %s is not known yet", name, step, want.pidFrom)
		}
		if res.Pid != wantPid {
			return fmt.Errorf("actor %s step %d: l_pid = %d, want %d (actor %s)", name, step, res.Pid, wantPid, want.pidFrom)
		}
	}
	return nil
}

type lockProc struct {
	name    string
	cmd     *exec.Cmd
	logPath string
	done    chan error
	exited  bool
}

func startLockProc(dir, name string, spec lockActorSpec) (*lockProc, error) {
	specDir := filepath.Join(dir, "specs")
	if err := os.MkdirAll(specDir, 0o755); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	specPath := filepath.Join(specDir, name+".json")
	if err := os.WriteFile(specPath, raw, 0o644); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return nil, err
	}
	logPath := filepath.Join(logDir, name+".log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), lockActorEnv+"="+specPath)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("start lock actor %s: %w", name, err)
	}
	proc := &lockProc{name: name, cmd: cmd, logPath: logPath, done: make(chan error, 1)}
	go func() {
		err := cmd.Wait()
		_ = logFile.Close()
		proc.done <- err
	}()
	return proc, nil
}

func (p *lockProc) wait(timeout time.Duration) error {
	if p.exited {
		return nil
	}
	select {
	case err := <-p.done:
		p.exited = true
		if err != nil {
			return fmt.Errorf("lock actor %s failed: %w%s", p.name, err, lockLogTail(p.logPath))
		}
		return nil
	case <-time.After(timeout):
		_ = p.cmd.Process.Kill()
		return fmt.Errorf("lock actor %s did not exit within %s%s", p.name, timeout, lockLogTail(p.logPath))
	}
}

func (p *lockProc) kill() {
	if p.exited {
		return
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

func lockLogTail(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return ""
	}
	if len(raw) > 2048 {
		raw = raw[len(raw)-2048:]
	}
	return "\nlog " + path + ":\n" + string(raw)
}

func waitLockResult(dir, actor string, step int, timeout time.Duration) (lockActorResult, error) {
	path := filepath.Join(dir, actor, fmt.Sprintf("result-%d.json", step))
	deadline := time.Now().Add(timeout)
	for {
		raw, err := os.ReadFile(path)
		if err == nil {
			var res lockActorResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return res, fmt.Errorf("actor %s step %d: %w", actor, step, err)
			}
			return res, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return lockActorResult{}, err
		}
		if time.Now().After(deadline) {
			return lockActorResult{}, fmt.Errorf("actor %s: no result for step %d", actor, step)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func readLockCounter(path string, want uint64) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	got, err := strconv.ParseUint(strings.TrimSpace(string(raw)), 16, 64)
	if err != nil {
		return fmt.Errorf("counter %s: %w", path, err)
	}
	if got != want {
		return fmt.Errorf("counter %s = %d, want %d (lost updates)", path, got, want)
	}
	return nil
}

// contentionTargets names the files of the contention phases. In the blackbox
// case the counters are read from the server backend, which also proves that
// the last lock-protected write reached the server.
type contentionTargets struct {
	WorkDir       string
	RecordFile    string
	RecordCounter string
	FlockFile     string
	FlockCounter  string
	CrossFile     string
}

func lockMixedContention(_ context.Context, env *harness.Env) error {
	return runLockContention(contentionTargets{
		WorkDir:       filepath.Join(env.CaseRoot, "locks"),
		RecordFile:    filepath.Join(env.MountDir, "lock-counter-record.txt"),
		RecordCounter: filepath.Join(env.BackendDir, "lock-counter-record.txt"),
		FlockFile:     filepath.Join(env.MountDir, "lock-counter-flock.txt"),
		FlockCounter:  filepath.Join(env.BackendDir, "lock-counter-flock.txt"),
		CrossFile:     filepath.Join(env.MountDir, "lock-cross-domain.txt"),
	})
}

func runLockContention(t contentionTargets) error {
	dir := t.WorkDir
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o755); err != nil {
		return err
	}
	if err := lockContendRecord(dir, t.RecordFile, t.RecordCounter, 4, 100); err != nil {
		return err
	}
	if err := lockContendFlock(dir, t.FlockFile, t.FlockCounter, 4, 100); err != nil {
		return err
	}
	return lockCrossDomain(t.CrossFile, dir)
}

func lockContendRecord(dir, target, counter string, actors, iterations int) error {
	if err := os.WriteFile(target, []byte("00000000"), 0o644); err != nil {
		return err
	}

	procs := make([]*lockProc, 0, actors)
	for i := 0; i < actors; i++ {
		proc, err := startLockProc(dir, fmt.Sprintf("record-%d", i), lockActorSpec{
			File:      target,
			ResultDir: filepath.Join(dir, "results", fmt.Sprintf("record-%d", i)),
			Steps: []lockActorStep{
				{Op: lockOpOpen, Slot: 0},
				{Op: lockOpContendRecord, Slot: 0, Start: 0, Len: 8, Count: iterations},
			},
		})
		if err != nil {
			return err
		}
		procs = append(procs, proc)
	}
	for _, proc := range procs {
		if err := proc.wait(60 * time.Second); err != nil {
			return err
		}
	}
	for i := 0; i < actors; i++ {
		res, err := waitLockResult(filepath.Join(dir, "results"), fmt.Sprintf("record-%d", i), 1, time.Second)
		if err != nil {
			return err
		}
		if len(res.Failures) > 0 {
			return fmt.Errorf("record contender %d: %v", i, res.Failures)
		}
		if res.Ops != iterations {
			return fmt.Errorf("record contender %d: %d iterations, want %d", i, res.Ops, iterations)
		}
	}
	return readLockCounter(counter, uint64(actors*iterations))
}

func lockContendFlock(dir, target, counter string, actors, iterations int) error {
	if err := os.WriteFile(target, []byte("00000000"), 0o644); err != nil {
		return err
	}

	procs := make([]*lockProc, 0, actors)
	for i := 0; i < actors; i++ {
		proc, err := startLockProc(dir, fmt.Sprintf("flock-%d", i), lockActorSpec{
			File:      target,
			ResultDir: filepath.Join(dir, "results", fmt.Sprintf("flock-%d", i)),
			Steps: []lockActorStep{
				{Op: lockOpOpen, Slot: 0},
				{Op: lockOpContendFlock, Slot: 0, Count: iterations},
			},
		})
		if err != nil {
			return err
		}
		procs = append(procs, proc)
	}
	for _, proc := range procs {
		if err := proc.wait(60 * time.Second); err != nil {
			return err
		}
	}
	for i := 0; i < actors; i++ {
		res, err := waitLockResult(filepath.Join(dir, "results"), fmt.Sprintf("flock-%d", i), 1, time.Second)
		if err != nil {
			return err
		}
		if len(res.Failures) > 0 {
			return fmt.Errorf("flock contender %d: %v", i, res.Failures)
		}
		if res.Ops != iterations {
			return fmt.Errorf("flock contender %d: %d iterations, want %d", i, res.Ops, iterations)
		}
	}
	return readLockCounter(counter, uint64(actors*iterations))
}

// lockCrossDomain checks that record locks and flocks never block each other.
func lockCrossDomain(target, dir string) error {
	if err := os.WriteFile(target, []byte("00000000"), 0o644); err != nil {
		return err
	}
	held := filepath.Join(dir, "cross-held")
	release := filepath.Join(dir, "cross-release")
	heldReverse := filepath.Join(dir, "cross-held-reverse")
	releaseReverse := filepath.Join(dir, "cross-release-reverse")

	// A record lock holder while flock probes run.
	holder, err := startLockProc(dir, "cross-record-holder", lockActorSpec{
		File:      target,
		ResultDir: filepath.Join(dir, "results", "cross-record-holder"),
		Steps: []lockActorStep{
			{Op: lockOpOpen, Slot: 0},
			{Op: lockOpSetlkw, Mode: "posix", Type: "wr", Start: 0, Len: 8, Slot: 0},
			{Op: lockOpSignal, Path: held},
			{Op: lockOpWait, Path: release},
			{Op: lockOpClose, Slot: 0},
		},
	})
	if err != nil {
		return err
	}
	if err := waitLockPath(held, 20*time.Second); err != nil {
		_ = holder.wait(time.Second)
		return err
	}

	probe, err := startLockProc(dir, "cross-flock-probe", lockActorSpec{
		File:      target,
		ResultDir: filepath.Join(dir, "results", "cross-flock-probe"),
		Steps: []lockActorStep{
			{Op: lockOpOpen, Slot: 0},
			{Op: lockOpWait, Path: held},
			{Op: lockOpFlockProbe, Slot: 0, Count: 50},
		},
	})
	if err != nil {
		return err
	}
	record, err := startLockProc(dir, "cross-record-probe", lockActorSpec{
		File:      target,
		ResultDir: filepath.Join(dir, "results", "cross-record-probe"),
		Steps: []lockActorStep{
			{Op: lockOpOpen, Slot: 0},
			{Op: lockOpWait, Path: held},
			{Op: lockOpContendRecord, Slot: 0, Start: 8, Len: 8, Count: 50},
		},
	})
	if err != nil {
		return err
	}
	for _, proc := range []*lockProc{probe, record} {
		if err := proc.wait(60 * time.Second); err != nil {
			return err
		}
	}
	if err := os.WriteFile(release, []byte("1"), 0o644); err != nil {
		return err
	}
	if err := holder.wait(20 * time.Second); err != nil {
		return err
	}
	for _, name := range []string{"cross-flock-probe", "cross-record-probe"} {
		res, err := waitLockResult(filepath.Join(dir, "results"), name, 2, time.Second)
		if err != nil {
			return err
		}
		if len(res.Failures) > 0 {
			return fmt.Errorf("%s: %v", name, res.Failures)
		}
	}

	// A flock holder while record probes run.
	flockHolder, err := startLockProc(dir, "cross-flock-holder", lockActorSpec{
		File:      target,
		ResultDir: filepath.Join(dir, "results", "cross-flock-holder"),
		Steps: []lockActorStep{
			{Op: lockOpOpen, Slot: 0},
			{Op: lockOpFlock, Type: "wr", Slot: 0, Blocking: true},
			{Op: lockOpSignal, Path: heldReverse},
			{Op: lockOpWait, Path: releaseReverse},
			{Op: lockOpClose, Slot: 0},
		},
	})
	if err != nil {
		return err
	}
	if err := waitLockPath(heldReverse, 20*time.Second); err != nil {
		_ = flockHolder.wait(time.Second)
		return err
	}
	recordProbe, err := startLockProc(dir, "cross-record-probe-reverse", lockActorSpec{
		File:      target,
		ResultDir: filepath.Join(dir, "results", "cross-record-probe-reverse"),
		Steps: []lockActorStep{
			{Op: lockOpOpen, Slot: 0},
			{Op: lockOpWait, Path: heldReverse},
			{Op: lockOpContendRecord, Slot: 0, Start: 0, Len: 8, Count: 50},
		},
	})
	if err != nil {
		return err
	}
	flockProbe, err := startLockProc(dir, "cross-flock-probe-reverse", lockActorSpec{
		File:      target,
		ResultDir: filepath.Join(dir, "results", "cross-flock-probe-reverse"),
		Steps: []lockActorStep{
			{Op: lockOpOpen, Slot: 0},
			{Op: lockOpWait, Path: heldReverse},
			{Op: lockOpFlockProbe, Slot: 0, Count: 50, ExpectBusy: true},
		},
	})
	if err != nil {
		return err
	}
	for _, proc := range []*lockProc{recordProbe, flockProbe} {
		if err := proc.wait(60 * time.Second); err != nil {
			return err
		}
	}
	if err := os.WriteFile(releaseReverse, []byte("1"), 0o644); err != nil {
		return err
	}
	if err := flockHolder.wait(20 * time.Second); err != nil {
		return err
	}
	for _, name := range []string{"cross-record-probe-reverse", "cross-flock-probe-reverse"} {
		res, err := waitLockResult(filepath.Join(dir, "results"), name, 2, time.Second)
		if err != nil {
			return err
		}
		if len(res.Failures) > 0 {
			return fmt.Errorf("%s: %v", name, res.Failures)
		}
	}
	return nil
}
