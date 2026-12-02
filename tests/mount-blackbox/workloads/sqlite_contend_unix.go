//go:build unix

package workloads

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"wsfs-core-mount-blackbox/harness"
)

func init() {
	All = append(All, sqliteContend{})
}

// sqliteContend has three sqlite3 instances, spread over two client mounts of
// the same server path, compete for the same database for a fixed duration.
// Every instance runs one transaction per sqlite3 process, so the test
// exercises cross-process and cross-client POSIX record locks.
type sqliteContend struct{}

func (sqliteContend) MountOptions() harness.MountOptions { return harness.MountOptions{} }
func (sqliteContend) Name() string                       { return "sqlite_contend" }
func (sqliteContend) MountCount() int {
	return 2
}
func (sqliteContend) Requires() []string { return []string{"sqlite3", "sh"} }
func (sqliteContend) Timeout() time.Duration {
	return 5 * time.Minute
}

type sqliteInstance struct {
	name  string
	mount int
	log   string
	count int
}

func (s sqliteContend) Run(ctx context.Context, env *harness.WorkloadEnv) error {
	duration := env.SQLiteDuration
	if duration <= 0 {
		duration = 30 * time.Second
	}

	dbDir := filepath.Join(env.Mounts[0].Dir, "sqlite-contend")
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		return err
	}
	db := filepath.Join(dbDir, "db.sqlite")

	if out, err := s.exec(ctx, db, `PRAGMA journal_mode=DELETE;`+
		`CREATE TABLE IF NOT EXISTS ctr(n INTEGER NOT NULL);`+
		`INSERT INTO ctr VALUES(0);`+
		`CREATE TABLE IF NOT EXISTS wins(inst TEXT NOT NULL);`); err != nil {
		env.Logf("init: %v\n%s", err, out)
		return fmt.Errorf("initialize database: %w", err)
	}
	mode, err := s.query(ctx, db, "PRAGMA journal_mode")
	if err != nil {
		return err
	}
	if !strings.EqualFold(mode, "delete") {
		return fmt.Errorf("journal mode = %q, want delete (WAL is not supported over a FUSE mount)", mode)
	}

	// Three instances over two mounts: two on mount 0, one on mount 1.
	instances := []sqliteInstance{
		{name: "i0", mount: 0, log: filepath.Join(env.LogsDir, "sqlite-i0.log")},
		{name: "i1", mount: 0, log: filepath.Join(env.LogsDir, "sqlite-i1.log")},
		{name: "i2", mount: 1, log: filepath.Join(env.LogsDir, "sqlite-i2.log")},
	}

	type running struct {
		instance *sqliteInstance
		cmd      *exec.Cmd
		file     *os.File
	}
	var procs []running
	for i := range instances {
		instance := &instances[i]
		dbPath := filepath.Join(env.Mounts[instance.mount].Dir, "sqlite-contend", "db.sqlite")
		transaction := "BEGIN IMMEDIATE; UPDATE ctr SET n=n+1; " +
			"INSERT INTO wins(inst) VALUES(" + sqliteString(instance.name) + "); COMMIT;"
		script := fmt.Sprintf(`deadline=$(( $(date +%%s) + %d ))
count=0
while [ "$(date +%%s)" -lt "$deadline" ]; do
  if sqlite3 -cmd '.timeout 10000' %s %s; then
    count=$((count+1))
  else
    rc=$?
    echo "SQLITE_ERROR rc=$rc"
    echo "COUNT $count"
    exit 1
  fi
done
echo "COUNT $count"
`, int(duration/time.Second), shellQuote(dbPath), shellQuote(transaction))

		file, err := os.Create(instance.log)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, "sh", "-c", script)
		cmd.Stdout = file
		cmd.Stderr = file
		if err := cmd.Start(); err != nil {
			_ = file.Close()
			return fmt.Errorf("start sqlite instance %s: %w", instance.name, err)
		}
		procs = append(procs, running{instance: instance, cmd: cmd, file: file})
	}

	var errs []string
	for _, proc := range procs {
		waitErr := proc.cmd.Wait()
		_ = proc.file.Close()
		raw, _ := os.ReadFile(proc.instance.log)
		output := string(raw)
		env.Logf("instance %s output:\n%s", proc.instance.name, output)

		count, ok := parseSQLiteCount(output)
		if !ok {
			errs = append(errs, fmt.Sprintf("instance %s: no COUNT line", proc.instance.name))
		}
		proc.instance.count = count
		if strings.Contains(output, "SQLITE_ERROR") {
			errs = append(errs, fmt.Sprintf("instance %s: sqlite error", proc.instance.name))
		}
		if waitErr != nil {
			errs = append(errs, fmt.Sprintf("instance %s: %v", proc.instance.name, waitErr))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}

	total := 0
	for _, instance := range instances {
		total += instance.count
	}
	env.Logf("transactions: %s = %d total", instanceCounts(instances), total)
	env.Note("transactions: %s, total %d", instanceCounts(instances), total)

	// Read the final state from the server backend, not through one of the
	// mounts: the two clients do not invalidate each other's data cache.
	backendDB := filepath.Join(env.BackendDir, "sqlite-contend", "db.sqlite")
	if _, err := os.Stat(backendDB); err != nil {
		return fmt.Errorf("backend database: %w", err)
	}

	counter, err := s.queryInt(ctx, backendDB, "SELECT n FROM ctr")
	if err != nil {
		return err
	}
	wins, err := s.queryInt(ctx, backendDB, "SELECT COUNT(*) FROM wins")
	if err != nil {
		return err
	}
	if counter != total {
		return fmt.Errorf("database counter = %d, instances reported %d successful transactions", counter, total)
	}
	if wins != total {
		return fmt.Errorf("wins table has %d rows, instances reported %d", wins, total)
	}
	integrity, err := s.query(ctx, backendDB, "PRAGMA integrity_check")
	if err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("integrity_check = %q", integrity)
	}
	env.Note("database: counter=%d, wins=%d, integrity_check=ok", counter, wins)

	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		path := filepath.Join(env.BackendDir, "sqlite-contend", "db.sqlite"+suffix)
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("database left a %s file behind", suffix)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (sqliteContend) exec(ctx context.Context, db string, sql string) (string, error) {
	cmd := exec.CommandContext(ctx, "sqlite3", db, sql)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (s sqliteContend) query(ctx context.Context, db, sql string) (string, error) {
	out, err := s.exec(ctx, db, sql)
	if err != nil {
		return "", fmt.Errorf("query %q: %w\n%s", sql, err, out)
	}
	return strings.TrimSpace(out), nil
}

func (s sqliteContend) queryInt(ctx context.Context, db, sql string) (int, error) {
	value, err := s.query(ctx, db, sql)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("query %q returned %q", sql, value)
	}
	return n, nil
}

var sqliteCountPattern = regexp.MustCompile(`(?m)^COUNT ([0-9]+)$`)

func parseSQLiteCount(output string) (int, bool) {
	match := sqliteCountPattern.FindStringSubmatch(output)
	if match == nil {
		return 0, false
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

func instanceCounts(instances []sqliteInstance) string {
	parts := make([]string, 0, len(instances))
	for _, instance := range instances {
		parts = append(parts, fmt.Sprintf("%s=%d", instance.name, instance.count))
	}
	return strings.Join(parts, " ")
}

// shellQuote quotes one argument for POSIX sh.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// sqliteString quotes one SQL string literal.
func sqliteString(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}
