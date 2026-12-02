//go:build unix

package workloads

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wsfs-core-mount-blackbox/harness"
)

func init() {
	All = append(All, gitRepo{})
}

const (
	gitRepoFiles       = 2000
	gitRepoFileSize    = 4096
	gitRepoTopDirs     = 4
	gitRepoSubDirs     = 2
	gitRepoFilesPerDir = gitRepoFiles / (gitRepoTopDirs * gitRepoSubDirs)
)

// gitRepo builds a repository inside the mount, commits it and clones it inside
// the same mount. It exercises the tree side of the filesystem: mkdir, write,
// rename, unlink, readdir and the stat/mtime agreement that git status relies
// on, plus mmap reads of the packfile.
type gitRepo struct{}

func (gitRepo) MountOptions() harness.MountOptions { return harness.MountOptions{} }
func (gitRepo) Name() string                       { return "git_repo" }
func (gitRepo) MountCount() int                    { return 1 }
func (gitRepo) Requires() []string                 { return []string{"git"} }
func (gitRepo) Timeout() time.Duration             { return 10 * time.Minute }

func (gitRepo) Run(ctx context.Context, env *harness.WorkloadEnv) error {
	base := filepath.Join(env.Mounts[0].Dir, "git-repo")
	repo := filepath.Join(base, "repo")
	clone := filepath.Join(base, "clone")
	home := filepath.Join(base, "home")
	for _, dir := range []string{repo, home} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}

	git := gitRunner{
		ctx: ctx,
		env: append(os.Environ(),
			"HOME="+home,
			"XDG_CONFIG_HOME="+home,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
			"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
		),
	}

	start := time.Now()
	if _, err := git.run(base, "-c", "init.defaultBranch=main", "init", "--quiet", repo); err != nil {
		return err
	}
	for _, cfg := range [][2]string{
		{"user.name", "wsfs"},
		{"user.email", "wsfs@example.invalid"},
		{"commit.gpgsign", "false"},
	} {
		if _, err := git.run(repo, "config", cfg[0], cfg[1]); err != nil {
			return err
		}
	}

	written := 0
	for top := 0; top < gitRepoTopDirs; top++ {
		for sub := 0; sub < gitRepoSubDirs; sub++ {
			dir := filepath.Join(repo, fmt.Sprintf("group%d", top), fmt.Sprintf("part%d", sub))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			for i := 0; i < gitRepoFilesPerDir; i++ {
				path := filepath.Join(dir, fmt.Sprintf("file%04d.bin", i))
				if err := writeGitRepoFile(path, written); err != nil {
					return err
				}
				written++
			}
		}
	}
	if written != gitRepoFiles {
		return fmt.Errorf("wrote %d files, want %d", written, gitRepoFiles)
	}

	if _, err := git.run(repo, "add", "-A"); err != nil {
		return err
	}
	if _, err := git.run(repo, "commit", "--quiet", "-m", "initial commit"); err != nil {
		return err
	}
	if err := requireCleanStatus(git, repo); err != nil {
		return err
	}
	env.Logf("committed %d files (%d KiB) in %s", written, written*gitRepoFileSize/1024, time.Since(start).Round(time.Millisecond))
	env.Note("repository: %d files x %d KiB in %d directories, committed in %s",
		written, gitRepoFileSize/1024, gitRepoTopDirs*gitRepoSubDirs, time.Since(start).Round(time.Millisecond))

	// --no-hardlinks forces the clone to write its own packfile through the
	// mount instead of linking the source objects.
	start = time.Now()
	if _, err := git.run(base, "clone", "--quiet", "--no-hardlinks", repo, clone); err != nil {
		return err
	}
	cloneTime := time.Since(start).Round(time.Millisecond)
	env.Logf("cloned repository in %s", cloneTime)

	if _, err := git.run(clone, "fsck", "--strict"); err != nil {
		return err
	}
	if err := requireCleanStatus(git, clone); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"diff", "--exit-code"},
		{"diff", "--cached", "--exit-code"},
	} {
		if out, err := git.run(clone, args...); err != nil {
			return fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, out)
		}
	}

	checked := 0
	err := filepath.WalkDir(clone, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() != gitRepoFileSize {
			return fmt.Errorf("%s: size %d, want %d", path, info.Size(), gitRepoFileSize)
		}
		checked++
		return nil
	})
	if err != nil {
		return err
	}
	if checked != gitRepoFiles {
		return fmt.Errorf("clone has %d files, want %d", checked, gitRepoFiles)
	}

	env.Note("clone: fsck --strict ok, status clean, %d files verified in %s", checked, cloneTime)
	return nil
}

func requireCleanStatus(git gitRunner, dir string) error {
	out, err := git.run(dir, "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return fmt.Errorf("git status is not clean in %s:\n%s", dir, out)
	}
	return nil
}

func writeGitRepoFile(path string, seed int) error {
	buf := make([]byte, gitRepoFileSize)
	header := fmt.Sprintf("file %d\n", seed)
	copy(buf, header)
	for i := len(header); i < len(buf); i++ {
		buf[i] = byte((seed*31 + i) % 251)
	}
	return os.WriteFile(path, buf, 0o644)
}

type gitRunner struct {
	ctx context.Context
	env []string
}

func (g gitRunner) run(dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(g.ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = g.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return string(out), nil
}
