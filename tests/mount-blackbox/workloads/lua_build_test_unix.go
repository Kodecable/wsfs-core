//go:build unix

package workloads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wsfs-core-mount-blackbox/harness"
)

func init() {
	All = append(All, luaBuildTest{})
}

// luaBuildTest copies a prepared Lua 5.4 source and official test tree into a
// mount, builds the interpreter with gcc inside the mount, and runs the
// official test suite on the produced binary. The resource tree has to contain
// src/ and testes/.
type luaBuildTest struct{}

func (luaBuildTest) MountOptions() harness.MountOptions { return harness.MountOptions{} }
func (luaBuildTest) Name() string                       { return "lua_build_test" }
func (luaBuildTest) MountCount() int {
	return 1
}
func (luaBuildTest) Requires() []string { return []string{"gcc", "make", "ar"} }
func (luaBuildTest) Timeout() time.Duration {
	return 15 * time.Minute
}

func (l luaBuildTest) Run(ctx context.Context, env *harness.WorkloadEnv) error {
	if env.LuaSrcDir == "" {
		return errors.New("lua_build_test requires --workload-resource-lua-src <dir>")
	}
	for _, sub := range []string{"src", "testes"} {
		info, err := os.Stat(filepath.Join(env.LuaSrcDir, sub))
		if err != nil {
			return fmt.Errorf("lua resource %q: %w", filepath.Join(env.LuaSrcDir, sub), err)
		}
		if !info.IsDir() {
			return fmt.Errorf("lua resource %q is not a directory", filepath.Join(env.LuaSrcDir, sub))
		}
	}

	work := filepath.Join(env.Mounts[0].Dir, "lua")
	start := time.Now()
	if err := copyTree(env.LuaSrcDir, work); err != nil {
		return fmt.Errorf("copy lua resources into the mount: %w", err)
	}
	env.Logf("copied %s to %s in %s", env.LuaSrcDir, work, time.Since(start).Round(time.Millisecond))

	start = time.Now()
	build := exec.CommandContext(ctx, "make", "posix")
	build.Dir = work
	out, err := build.CombinedOutput()
	env.Logf("make posix (%s): err=%v\n%s", time.Since(start).Round(time.Millisecond), err, tailBytes(out, 16384))
	if err != nil {
		return fmt.Errorf("build lua inside the mount: %w", err)
	}
	env.Note("build: make posix passed in %s", time.Since(start).Round(time.Millisecond))

	luaBin := filepath.Join(work, "src", "lua")
	if info, err := os.Stat(luaBin); err != nil {
		return fmt.Errorf("built lua binary: %w", err)
	} else if info.Mode()&0o111 == 0 {
		return errors.New("built lua binary is not executable")
	}

	version, err := exec.CommandContext(ctx, luaBin, "-v").CombinedOutput()
	env.Logf("lua -v: %s", strings.TrimSpace(string(version)))
	if err != nil {
		return fmt.Errorf("run lua -v: %w", err)
	}
	if !strings.Contains(string(version), "Lua 5.4") {
		return fmt.Errorf("unexpected lua version output %q", version)
	}

	// all.lua re-executes ./lua from the test directory.
	if err := copyExecutable(luaBin, filepath.Join(work, "testes", "lua")); err != nil {
		return fmt.Errorf("install lua into testes: %w", err)
	}

	start = time.Now()
	suite := exec.CommandContext(ctx, "./lua", "-e", "_U=true", "all.lua")
	suite.Dir = filepath.Join(work, "testes")
	out, err = suite.CombinedOutput()
	env.Logf("official lua tests (%s): err=%v\n%s", time.Since(start).Round(time.Millisecond), err, tailBytes(out, 32768))
	if err != nil {
		return fmt.Errorf("official lua tests failed: %w", err)
	}
	if !strings.Contains(string(out), "final OK") {
		return errors.New("official lua tests finished without 'final OK'")
	}
	env.Note("official tests: ./lua -e \"_U=true\" all.lua passed in %s", time.Since(start).Round(time.Millisecond))
	return nil
}

func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm()|0o700)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		return copyExecutable(path, target)
	})
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, info.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func tailBytes(data []byte, limit int) []byte {
	if len(data) <= limit {
		return data
	}
	return data[len(data)-limit:]
}
