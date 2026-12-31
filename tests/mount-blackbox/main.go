package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wsfs-core-mount-blackbox/cases"
	"wsfs-core-mount-blackbox/harness"
	"wsfs-core-mount-blackbox/workloads"
)

func main() {
	os.Exit(run())
}

func run() int {
	// A lock case starts this binary again to play a scripted actor process.
	if handled, code := cases.RunLockActorFromEnv(); handled {
		return code
	}
	// sqlite_contend starts this binary again to run one of its clients.
	if handled, code := workloads.RunSQLiteActorFromEnv(); handled {
		return code
	}

	var (
		wsfsBin      = flag.String("wsfs-bin", defaultWsfsBin(), "Path to wsfs executable for both server and client")
		serverBin    = flag.String("server-bin", "", "Override the wsfs executable for serve")
		clientBin    = flag.String("client-bin", "", "Override the wsfs executable for mount")
		workRoot     = flag.String("work-root", defaultWorkRoot(), "Directory for per-case work artifacts")
		endpoint     = flag.String("endpoint", "", "Existing WSFS endpoint; when set, only start the mount client")
		endpointRoot = flag.String("endpoint-work-root", "", "Relative remote work root under --endpoint")
		advanced     = flag.Bool("advanced", false, "Enable Linux advanced filesystem cases with a managed Btrfs backend")
		sudoPath     = flag.String("sudo", "sudo", "Privilege escalation executable for managed Btrfs setup")
		keepWork     = flag.Bool("keep-work", false, "Keep per-case work directory on success too")
		listCases    = flag.Bool("list", false, "List available cases and exit")
		timeout      = flag.Duration("timeout", 30*time.Second, "Per-case timeout")
	)
	var workloadNames []string
	flag.Func("workload", "Run a workload instead of cases; may be repeated", func(value string) error {
		workloadNames = append(workloadNames, value)
		return nil
	})
	workloadSQLiteDuration := flag.Duration("workload-sqlite-duration", 30*time.Second, "sqlite_contend: how long the instances compete")
	workloadLuaSrc := flag.String("workload-resource-lua-src", "", "Directory with src/ and testes/ for the lua_build_test workload")
	workloadPjdfstestDir := flag.String("workload-resource-pjdfstest", "", "Directory of a built pjdfstest tree (pjdfstest executable and tests/)")
	workloadPjdfstestAllowNonExt4 := flag.Bool("workload-pjdfstest-allow-non-ext4", false, "Run the pjdfstest workload even when the backing store is not ext4; results are not adjusted")
	flag.Parse()

	wsfsPath, err := selectWsfsBinary(*wsfsBin, flagWasSet("wsfs-bin"), os.Getenv("WSFS_BIN"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	if *listCases {
		for _, info := range cases.List() {
			if info.Advanced {
				fmt.Printf("%s [advanced]\n", info.Name)
			} else {
				fmt.Println(info.Name)
			}
		}
		for _, w := range workloads.List() {
			fmt.Printf("%s [workload]\n", w.Name())
		}
		return 0
	}

	cfg := harness.Config{
		WsfsBin:   wsfsPath,
		ServerBin: *serverBin,
		ClientBin: *clientBin,
		WorkRoot:  *workRoot,
		KeepWork:  *keepWork,
	}
	if len(workloadNames) > 0 {
		return runWorkloads(cfg, workloadNames, harness.WorkloadOptions{
			SQLiteDuration:        *workloadSQLiteDuration,
			LuaSrcDir:             *workloadLuaSrc,
			PjdfstestDir:          *workloadPjdfstestDir,
			PjdfstestAllowNonExt4: *workloadPjdfstestAllowNonExt4,
		})
	}

	selected, err := cases.Lookup(flag.Args(), *advanced)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	cfg.Endpoint = *endpoint
	cfg.EndpointRoot = *endpointRoot
	cfg.Advanced = *advanced
	cfg.SudoPath = *sudoPath
	runner, err := harness.NewRunner(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := runner.Prepare(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if artifactDir := runner.AdvancedArtifactDir(); artifactDir != "" {
			fmt.Fprintf(os.Stderr, "advanced storage artifacts: %s\n", artifactDir)
		}
		if closeErr := runner.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "close test environment: %v\n", closeErr)
		}
		return 1
	}

	failures := 0
	skips := 0
	for _, c := range selected {
		fmt.Printf("=== RUN   %s\n", c.Name())
		ctx, cancel := context.WithTimeout(context.Background(), *timeout)
		result := runner.RunCase(ctx, c)
		cancel()

		if result.Err == nil {
			fmt.Printf("--- PASS: %s\n", c.Name())
			continue
		}
		if harness.IsSkip(result.Err) {
			skips++
			fmt.Printf("--- SKIP: %s\n", c.Name())
			fmt.Printf("    reason: %v\n", result.Err)
			continue
		}

		failures++
		fmt.Printf("--- FAIL: %s\n", c.Name())
		fmt.Printf("    workdir: %s\n", result.WorkDir)
		fmt.Printf("    error: %v\n", result.Err)
		if artifactDir := runner.AdvancedArtifactDir(); artifactDir != "" {
			fmt.Printf("    advanced storage: %s\n", artifactDir)
		}
		if *endpoint == "" {
			printLogTail("server.log", filepath.Join(result.WorkDir, "logs", "server.log"))
		}
		printLogTail("mount.log", filepath.Join(result.WorkDir, "logs", "mount.log"))
	}
	if err := runner.Close(); err != nil {
		failures++
		fmt.Fprintf(os.Stderr, "close test environment: %v\n", err)
		if artifactDir := runner.AdvancedArtifactDir(); artifactDir != "" {
			fmt.Fprintf(os.Stderr, "advanced storage artifacts: %s\n", artifactDir)
		}
	}

	if failures != 0 {
		fmt.Printf("\nFAIL: %d case(s) failed", failures)
		if skips != 0 {
			fmt.Printf(", %d skipped", skips)
		}
		fmt.Println()
		return 1
	}
	fmt.Printf("\nPASS: %d case(s)", len(selected)-skips)
	if skips != 0 {
		fmt.Printf(", %d skipped", skips)
	}
	fmt.Println()
	return 0
}

func runWorkloads(cfg harness.Config, names []string, opt harness.WorkloadOptions) int {
	selected := make([]harness.Workload, 0, len(names))
	for _, name := range names {
		w, ok := workloads.Lookup(name)
		if !ok {
			fmt.Fprintf(os.Stderr, "unknown workload %q\n", name)
			return 2
		}
		selected = append(selected, w)
	}

	runner, err := harness.NewRunner(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := runner.Prepare(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = runner.Close()
		return 2
	}

	failures := 0
	for _, w := range selected {
		fmt.Printf("=== RUN   %s [workload]\n", w.Name())
		ctx, cancel := context.WithTimeout(context.Background(), w.Timeout())
		result := runner.RunWorkload(ctx, w, opt)
		cancel()

		if result.Err == nil {
			fmt.Printf("--- PASS: %s\n", w.Name())
			for _, line := range result.Summary {
				fmt.Printf("    %s\n", line)
			}
			continue
		}
		failures++
		fmt.Printf("--- FAIL: %s\n", w.Name())
		fmt.Printf("    workdir: %s\n", result.WorkDir)
		fmt.Printf("    error: %v\n", result.Err)
		for _, line := range result.Summary {
			fmt.Printf("    %s\n", line)
		}
		printLogTail("server.log", filepath.Join(result.WorkDir, "logs", "server.log"))
		if mounts, _ := filepath.Glob(filepath.Join(result.WorkDir, "logs", "mount-*.log")); len(mounts) > 0 {
			for _, path := range mounts {
				printLogTail(filepath.Base(path), path)
			}
		}
		printLogTail("workload.log", filepath.Join(result.WorkDir, "logs", "workload.log"))
	}
	if err := runner.Close(); err != nil {
		failures++
		fmt.Fprintf(os.Stderr, "close test environment: %v\n", err)
	}
	if failures != 0 {
		fmt.Printf("\nFAIL: %d workload(s) failed\n", failures)
		return 1
	}
	fmt.Printf("\nPASS: %d workload(s)\n", len(selected))
	return 0
}

func printLogTail(label string, path string) {
	fmt.Printf("    %s tail:\n", label)
	if err := harness.CopyTail(os.Stdout, path, 4096); err != nil {
		fmt.Printf("      <unable to read %s: %v>\n", path, err)
		return
	}
	if !strings.HasSuffix(path, "\n") {
		fmt.Println()
	}
}

func defaultWorkRoot() string {
	return filepath.Clean(filepath.Join("..", "..", "run", "mount-blackbox"))
}

func defaultWsfsBin() string {
	for _, candidate := range []string{
		filepath.Clean(filepath.Join("..", "..", "build", "output", "wsfs-linux-amd64")),
		filepath.Clean(filepath.Join("..", "..", "build", "output", "wsfs")),
		"wsfs",
	} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "wsfs"
}

func selectWsfsBinary(flagValue string, flagSet bool, environmentValue string) (string, error) {
	if flagSet && environmentValue != "" {
		return "", errors.New("WSFS_BIN cannot be used together with --wsfs-bin")
	}
	if environmentValue != "" {
		return environmentValue, nil
	}
	return flagValue, nil
}

func flagWasSet(name string) bool {
	set := false
	flag.Visit(func(current *flag.Flag) {
		if current.Name == name {
			set = true
		}
	})
	return set
}
