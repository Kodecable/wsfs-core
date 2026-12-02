//go:build linux && cgo

package workloads

import (
	"context"
	"database/sql"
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

	sqlite3 "github.com/mattn/go-sqlite3"
)

const (
	sqliteActorEnv     = "WSFS_SQLITE_ACTOR"
	sqliteActorDBEnv   = "WSFS_SQLITE_DB"
	sqliteActorInstEnv = "WSFS_SQLITE_INSTANCE"
	sqliteActorEndEnv  = "WSFS_SQLITE_DEADLINE"
)

const (
	sqliteDir  = "sqlite-contend"
	sqliteFile = "db.sqlite"
)

func init() {
	All = append(All, sqliteContend{})
}

// sqliteContend has three long-lived SQLite clients, spread over two client
// mounts of the same server path, compete for the same database for a fixed
// duration. Each client keeps one connection open and runs BEGIN IMMEDIATE
// transactions for its whole lifetime, so the workload exercises cross-process
// and cross-client POSIX record locks instead of process startup locking.
//
// Every client is its own process, so the clients are started as
// re-executions of the test binary; RunSQLiteActorFromEnv plays one of them.
// The workload is Linux-only because it relies on --no-cache, which only the
// Linux mount implements.
type sqliteContend struct{}

func (sqliteContend) MountOptions() harness.MountOptions {
	// Bypass the page cache: the clients must see each other's committed pages,
	// and the workload tests the locks, not the cache invalidation.
	return harness.MountOptions{CacheMode: harness.MountCacheNone}
}
func (sqliteContend) Name() string           { return "sqlite_contend" }
func (sqliteContend) MountCount() int        { return 2 }
func (sqliteContend) Requires() []string     { return nil }
func (sqliteContend) Timeout() time.Duration { return 5 * time.Minute }

func (sqliteContend) Run(ctx context.Context, env *harness.WorkloadEnv) error {
	duration := env.SQLiteDuration
	if duration <= 0 {
		duration = 30 * time.Second
	}
	if len(env.Mounts) < 2 {
		return fmt.Errorf("sqlite_contend needs two mounts, got %d", len(env.Mounts))
	}

	dbDir := filepath.Join(env.Mounts[0].Dir, sqliteDir)
	if err := os.MkdirAll(dbDir, 0o755); err != nil {
		return err
	}
	if err := initSQLite(ctx, filepath.Join(dbDir, sqliteFile)); err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate test binary: %w", err)
	}

	// Three instances over two mounts: two on mount 0, one on mount 1.
	instances := []struct {
		name  string
		mount int
	}{
		{name: "i0", mount: 0},
		{name: "i1", mount: 0},
		{name: "i2", mount: 1},
	}
	deadline := time.Now().Add(duration)
	type actor struct {
		name string
		cmd  *exec.Cmd
		file *os.File
		log  string
	}
	actors := make([]actor, 0, len(instances))
	for _, instance := range instances {
		logPath := filepath.Join(env.LogsDir, "sqlite-"+instance.name+".log")
		file, err := os.Create(logPath)
		if err != nil {
			return err
		}
		cmd := exec.CommandContext(ctx, exe)
		cmd.Env = append(os.Environ(),
			sqliteActorEnv+"=1",
			sqliteActorDBEnv+"="+filepath.Join(env.Mounts[instance.mount].Dir, sqliteDir, sqliteFile),
			sqliteActorInstEnv+"="+instance.name,
			sqliteActorEndEnv+"="+strconv.FormatInt(deadline.UnixNano(), 10),
		)
		cmd.Stdout = file
		cmd.Stderr = file
		if err := cmd.Start(); err != nil {
			_ = file.Close()
			return fmt.Errorf("start sqlite actor %s: %w", instance.name, err)
		}
		actors = append(actors, actor{name: instance.name, cmd: cmd, file: file, log: logPath})
	}

	counts := make(map[string]int, len(actors))
	var errs []string
	for i := range actors {
		a := &actors[i]
		waitErr := a.cmd.Wait()
		_ = a.file.Close()
		a.file = nil
		raw, _ := os.ReadFile(a.log)
		env.Logf("instance %s output:\n%s", a.name, raw)
		count, ok := parseSQLiteCount(string(raw))
		if !ok {
			errs = append(errs, fmt.Sprintf("instance %s: no COUNT line", a.name))
		}
		counts[a.name] = count
		if waitErr != nil {
			errs = append(errs, fmt.Sprintf("instance %s: %v", a.name, waitErr))
		}
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}

	total := 0
	for _, instance := range instances {
		total += counts[instance.name]
	}
	env.Logf("transactions: i0=%d i1=%d i2=%d, total %d", counts["i0"], counts["i1"], counts["i2"], total)
	env.Note("transactions: i0=%d i1=%d i2=%d, total %d", counts["i0"], counts["i1"], counts["i2"], total)

	// Read the final state from the server backend, not through one of the
	// mounts: the two clients do not invalidate each other's data cache.
	backendDB := filepath.Join(env.BackendDir, sqliteDir, sqliteFile)
	if _, err := os.Stat(backendDB); err != nil {
		return fmt.Errorf("backend database: %w", err)
	}
	state, err := readSQLiteState(ctx, backendDB)
	if err != nil {
		return err
	}
	if state.counter != total {
		return fmt.Errorf("database counter = %d, instances reported %d successful transactions", state.counter, total)
	}
	if state.rows != total {
		return fmt.Errorf("runs table has %d rows, instances reported %d", state.rows, total)
	}
	if state.believedTotal != total {
		return fmt.Errorf("believed counter sums to %d, instances reported %d", state.believedTotal, total)
	}
	for _, instance := range instances {
		if state.believed[instance.name] != counts[instance.name] {
			return fmt.Errorf("believed counter for %s = %d, instance reported %d",
				instance.name, state.believed[instance.name], counts[instance.name])
		}
	}
	if state.integrity != "ok" {
		return fmt.Errorf("integrity_check = %q", state.integrity)
	}
	env.Note("database: counter=%d, believed=%d, rows=%d, integrity_check=ok",
		state.counter, state.believedTotal, state.rows)

	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		path := backendDB + suffix
		if _, err := os.Stat(path); err == nil {
			return fmt.Errorf("database left a %s file behind", suffix)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func initSQLite(ctx context.Context, path string) error {
	db, err := openSQLite(path)
	if err != nil {
		return err
	}
	defer db.Close()

	if err := configureSQLite(ctx, db); err != nil {
		return err
	}
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return err
	}
	if !strings.EqualFold(mode, "delete") {
		return fmt.Errorf("journal mode = %q, want delete (WAL is not supported over a FUSE mount)", mode)
	}
	for _, stmt := range []string{
		"CREATE TABLE ctr(n INTEGER NOT NULL)",
		"INSERT INTO ctr VALUES(0)",
		"CREATE TABLE believed(inst TEXT PRIMARY KEY, n INTEGER NOT NULL)",
		"INSERT INTO believed VALUES('i0', 0), ('i1', 0), ('i2', 0)",
		"CREATE TABLE runs(id INTEGER PRIMARY KEY, inst TEXT NOT NULL)",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("%s: %w", stmt, err)
		}
	}
	return nil
}

// openSQLite opens one connection and keeps it: the PRAGMAs are per connection.
func openSQLite(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	return db, nil
}

func configureSQLite(ctx context.Context, db *sql.DB) error {
	// The rollback journal is part of the workload: it creates, syncs and
	// deletes a journal file for every transaction, and its locking follows the
	// same record locks. WAL needs shared memory and is not supported here.
	for _, pragma := range []string{
		"PRAGMA journal_mode=DELETE",
		"PRAGMA busy_timeout=10000",
	} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			return fmt.Errorf("%s: %w", pragma, err)
		}
	}
	return nil
}

// RunSQLiteActorFromEnv reports whether this process was started as one of the
// sqlite clients and, if so, runs it. The blackbox binary and the package tests
// call it before doing any other work.
func RunSQLiteActorFromEnv() (bool, int) {
	if os.Getenv(sqliteActorEnv) == "" {
		return false, 0
	}
	return true, runSQLiteActor()
}

func runSQLiteActor() int {
	path := os.Getenv(sqliteActorDBEnv)
	instance := os.Getenv(sqliteActorInstEnv)
	deadlineNanos, err := strconv.ParseInt(os.Getenv(sqliteActorEndEnv), 10, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sqlite actor %s: bad deadline: %v\n", instance, err)
		return 1
	}
	deadline := time.Unix(0, deadlineNanos)

	ctx := context.Background()
	db, err := openSQLite(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sqlite actor %s: open: %v\n", instance, err)
		return 1
	}
	defer db.Close()
	if err := configureSQLite(ctx, db); err != nil {
		fmt.Fprintf(os.Stderr, "sqlite actor %s: configure: %v\n", instance, err)
		return 1
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sqlite actor %s: connection: %v\n", instance, err)
		return 1
	}
	defer conn.Close()

	count := 0
	backoff := 2 * time.Millisecond
	for time.Now().Before(deadline) {
		err := sqliteTransaction(ctx, conn, instance)
		switch {
		case err == nil:
			count++
			backoff = 2 * time.Millisecond
		case isSQLiteBusy(err):
			time.Sleep(backoff)
			if backoff < 50*time.Millisecond {
				backoff *= 2
			}
		default:
			fmt.Fprintf(os.Stderr, "sqlite actor %s: %v\n", instance, err)
			fmt.Printf("COUNT %d\n", count)
			return 1
		}
	}
	fmt.Printf("COUNT %d\n", count)
	return 0
}

// sqliteTransaction commits one unit of work: the three statements are the
// proof that a transaction is all-or-nothing across the mounts.
func sqliteTransaction(ctx context.Context, conn *sql.Conn, instance string) error {
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	rollback := func(err error) error {
		if _, rbErr := conn.ExecContext(ctx, "ROLLBACK"); rbErr != nil {
			return fmt.Errorf("%w (rollback: %v)", err, rbErr)
		}
		return err
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO runs(inst) VALUES(?)", instance); err != nil {
		return rollback(err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE ctr SET n = n + 1"); err != nil {
		return rollback(err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE believed SET n = n + 1 WHERE inst = ?", instance); err != nil {
		return rollback(err)
	}
	for attempt := 0; ; attempt++ {
		_, err := conn.ExecContext(ctx, "COMMIT")
		if err == nil {
			return nil
		}
		if !isSQLiteBusy(err) || attempt == 100 {
			return rollback(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func isSQLiteBusy(err error) bool {
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code == sqlite3.ErrBusy || sqliteErr.Code == sqlite3.ErrLocked
	}
	return false
}

type sqliteState struct {
	counter       int
	believedTotal int
	rows          int
	believed      map[string]int
	integrity     string
}

func readSQLiteState(ctx context.Context, path string) (sqliteState, error) {
	state := sqliteState{believed: map[string]int{}}
	db, err := openSQLite(path)
	if err != nil {
		return state, err
	}
	defer db.Close()

	if err := db.QueryRowContext(ctx, "SELECT n FROM ctr").Scan(&state.counter); err != nil {
		return state, err
	}

	rows, err := db.QueryContext(ctx, "SELECT inst, n FROM believed")
	if err != nil {
		return state, err
	}
	for rows.Next() {
		var instance string
		var n int
		if err := rows.Scan(&instance, &n); err != nil {
			rows.Close()
			return state, err
		}
		state.believed[instance] = n
		state.believedTotal += n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return state, err
	}

	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM runs").Scan(&state.rows); err != nil {
		return state, err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&state.integrity); err != nil {
		return state, err
	}
	return state, nil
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
