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
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		wsfsBin       = flag.String("wsfs-bin", defaultWsfsBin(), "Path to wsfs executable")
		workRoot      = flag.String("work-root", defaultWorkRoot(), "Directory for per-case work artifacts")
		endpoint      = flag.String("endpoint", "", "Existing WSFS endpoint; when set, only start the mount client")
		endpointRoot  = flag.String("endpoint-work-root", "", "Relative remote work root under --endpoint")
		advanced      = flag.Bool("advanced", false, "Enable Linux advanced filesystem cases with a managed Btrfs backend")
		sudoPath      = flag.String("sudo", "sudo", "Privilege escalation executable for managed Btrfs setup")
		keepWork      = flag.Bool("keep-work", false, "Keep per-case work directory on success too")
		listCases     = flag.Bool("list", false, "List available cases and exit")
		structTimeout = flag.Int("struct-timeout", 0, "Mount --struct-timeout seconds")
		timeout       = flag.Duration("timeout", 30*time.Second, "Per-case timeout")
	)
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
		return 0
	}

	selected, err := cases.Lookup(flag.Args(), *advanced)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	runner, err := harness.NewRunner(harness.Config{
		WsfsBin:       wsfsPath,
		WorkRoot:      *workRoot,
		Endpoint:      *endpoint,
		EndpointRoot:  *endpointRoot,
		Advanced:      *advanced,
		SudoPath:      *sudoPath,
		StructTimeout: *structTimeout,
		KeepWork:      *keepWork,
	})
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
		filepath.Clean(filepath.Join("..", "..", "build", "wsfs-linux-amd64")),
		filepath.Clean(filepath.Join("..", "..", "build", "wsfs")),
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
