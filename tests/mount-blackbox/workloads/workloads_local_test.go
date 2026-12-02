//go:build unix

package workloads

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wsfs-core-mount-blackbox/harness"
)

// These tests run the workload logic against ordinary local paths, which
// exercises the scripts, the counting and the verification without a mount.

func TestGitRepoLocal(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	env := &harness.WorkloadEnv{
		Name:    "git_repo",
		Root:    dir,
		LogsDir: dir,
		LogPath: filepath.Join(dir, "workload.log"),
		Mounts:  []harness.Mount{{Index: 0, Dir: dir}},
	}
	if err := (gitRepo{}).Run(context.Background(), env); err != nil {
		raw, _ := os.ReadFile(env.LogPath)
		t.Fatalf("%v\nlog:\n%s", err, raw)
	}
}

func TestLuaBuildLocal(t *testing.T) {
	src := os.Getenv("WSFS_LUA_SRC")
	if src == "" {
		t.Skip("WSFS_LUA_SRC is not set")
	}
	dir := t.TempDir()
	env := &harness.WorkloadEnv{
		Name:      "lua_build_test",
		Root:      dir,
		LogsDir:   dir,
		LogPath:   filepath.Join(dir, "workload.log"),
		Mounts:    []harness.Mount{{Index: 0, Dir: dir}},
		LuaSrcDir: src,
	}
	if err := (luaBuildTest{}).Run(context.Background(), env); err != nil {
		raw, _ := os.ReadFile(env.LogPath)
		t.Fatalf("%v\nlog:\n%s", err, raw)
	}
}
