//go:build linux

package cases

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"wsfs-core-mount-blackbox/harness"

	"golang.org/x/sys/unix"
)

func init() {
	cases = append(cases,
		testCase{name: "times_pass_through", run: timesPassThrough},
		testCase{name: "btime_pass_through", run: btimePassThrough},
		testCase{name: "inode_identity_and_hardlink", run: inodeIdentityAndHardlink},
		testCase{name: "readdir_ino_matches_stat", run: readdirInoMatchesStat},
		testCase{name: "utimensat_through_mount", run: utimensatThroughMount},
	)
}

func requireOwnServer(env *harness.Env, what string) error {
	if !env.OwnServer {
		return harness.Skip(what + " requires a harness-managed server")
	}
	return nil
}

func statOf(path string) (*syscall.Stat_t, error) {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

func statxBtime(path string) (time.Time, bool, error) {
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BTIME, &stx); err != nil {
		return time.Time{}, false, err
	}
	if stx.Mask&unix.STATX_BTIME == 0 {
		return time.Time{}, false, nil
	}
	return time.Unix(stx.Btime.Sec, int64(stx.Btime.Nsec)), true, nil
}

// timesPassThrough creates a file on the backend (inside a directory that the
// mount has never listed, so no cached listing hides it) with distinct atime
// and mtime values, then checks that all three times are transmitted unchanged.
func timesPassThrough(_ context.Context, env *harness.Env) error {
	if err := requireOwnServer(env, "backend timestamps"); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(env.MountDir, "times"), 0o755); err != nil {
		return err
	}
	backendFile := filepath.Join(env.BackendDir, "times", "file.txt")
	if err := os.WriteFile(backendFile, []byte("times"), 0o644); err != nil {
		return err
	}
	atime := time.Unix(1_600_000_001, 123456789)
	mtime := time.Unix(1_700_000_002, 987654321)
	if err := os.Chtimes(backendFile, atime, mtime); err != nil {
		return err
	}

	backendStat, err := statOf(backendFile)
	if err != nil {
		return err
	}
	mountStat, err := statOf(filepath.Join(env.MountDir, "times", "file.txt"))
	if err != nil {
		return err
	}
	if mountStat.Atim != backendStat.Atim {
		return fmt.Errorf("mount atime %v, backend atime %v", mountStat.Atim, backendStat.Atim)
	}
	if mountStat.Mtim != backendStat.Mtim {
		return fmt.Errorf("mount mtime %v, backend mtime %v", mountStat.Mtim, backendStat.Mtim)
	}
	if mountStat.Ctim != backendStat.Ctim {
		return fmt.Errorf("mount ctime %v, backend ctime %v", mountStat.Ctim, backendStat.Ctim)
	}
	if mountStat.Mtim.Sec == mountStat.Atim.Sec {
		return fmt.Errorf("backend atime and mtime were not distinct, test is ineffective")
	}
	return nil
}

// btimePassThrough checks that statx(STATX_BTIME) through the mount reports the
// same birth time as the backend, when the backend reports one, and that the
// value survives a rename.
func btimePassThrough(_ context.Context, env *harness.Env) error {
	if err := requireOwnServer(env, "backend birth time"); err != nil {
		return err
	}
	oldPath := filepath.Join(env.MountDir, "btime-old.txt")
	newPath := filepath.Join(env.MountDir, "btime-new.txt")
	if err := os.WriteFile(oldPath, []byte("btime"), 0o644); err != nil {
		return err
	}

	backendTime, backendHas, err := statxBtime(filepath.Join(env.BackendDir, "btime-old.txt"))
	if err != nil {
		return err
	}
	mountTime, mountHas, err := statxBtime(oldPath)
	if err != nil {
		return err
	}
	if mountHas != backendHas {
		return fmt.Errorf("mount reports STATX_BTIME=%v, backend reports %v", mountHas, backendHas)
	}
	if mountHas {
		if !mountTime.Equal(backendTime) {
			return fmt.Errorf("mount btime %v, backend btime %v", mountTime, backendTime)
		}
		if mountTime.After(time.Now()) {
			return fmt.Errorf("mount btime %v is in the future", mountTime)
		}
	}

	if err := os.Rename(oldPath, newPath); err != nil {
		return err
	}
	renamedTime, renamedHas, err := statxBtime(newPath)
	if err != nil {
		return err
	}
	if renamedHas != mountHas {
		return fmt.Errorf("btime availability changed across rename: %v -> %v", mountHas, renamedHas)
	}
	if renamedHas && !renamedTime.Equal(mountTime) {
		return fmt.Errorf("btime changed across rename: %v -> %v", mountTime, renamedTime)
	}
	return nil
}

// inodeIdentityAndHardlink checks that the identity of a file survives a
// rename and is shared by hard links, including through a fresh lookup of a
// link created after the rename.
func inodeIdentityAndHardlink(_ context.Context, env *harness.Env) error {
	if err := requireOwnServer(env, "backend hard links"); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(env.MountDir, "links"), 0o755); err != nil {
		return err
	}
	backendDir := filepath.Join(env.BackendDir, "links")
	if err := os.WriteFile(filepath.Join(backendDir, "a"), []byte("x"), 0o644); err != nil {
		return err
	}
	if err := os.Link(filepath.Join(backendDir, "a"), filepath.Join(backendDir, "b")); err != nil {
		return err
	}

	inoA, nlinkA, err := statInoNlink(filepath.Join(env.MountDir, "links", "a"))
	if err != nil {
		return err
	}
	inoB, nlinkB, err := statInoNlink(filepath.Join(env.MountDir, "links", "b"))
	if err != nil {
		return err
	}
	if inoA != inoB {
		return fmt.Errorf("hard link paths have different inode numbers: %#x vs %#x", inoA, inoB)
	}
	if nlinkA != 2 || nlinkB != 2 {
		return fmt.Errorf("hard link count = %d/%d, want 2", nlinkA, nlinkB)
	}

	if err := os.Rename(filepath.Join(env.MountDir, "links", "a"), filepath.Join(env.MountDir, "links", "c")); err != nil {
		return err
	}
	inoC, _, err := statInoNlink(filepath.Join(env.MountDir, "links", "c"))
	if err != nil {
		return err
	}
	if inoC != inoA {
		return fmt.Errorf("inode number changed across rename: %#x -> %#x", inoA, inoC)
	}

	if err := os.Link(filepath.Join(backendDir, "c"), filepath.Join(backendDir, "d")); err != nil {
		return err
	}
	inoD, nlinkD, err := statInoNlink(filepath.Join(env.MountDir, "links", "d"))
	if err != nil {
		return err
	}
	if inoD != inoA {
		return fmt.Errorf("fresh lookup of a hard link returned inode %#x, want %#x", inoD, inoA)
	}
	if nlinkD != 3 {
		return fmt.Errorf("link count after adding a third name = %d, want 3", nlinkD)
	}
	return nil
}

// readdirInoMatchesStat checks that the inode numbers returned by readdir
// agree with stat for the same entries.
func readdirInoMatchesStat(_ context.Context, env *harness.Env) error {
	dir := filepath.Join(env.MountDir, "readdir-ino")
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	names := []string{"one", "two", "three"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644); err != nil {
			return err
		}
	}

	dirInos, err := readDirInos(dir)
	if err != nil {
		return err
	}
	seen := map[uint64]string{}
	for _, name := range names {
		ino, _, err := statInoNlink(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if got := dirInos[name]; got != ino {
			return fmt.Errorf("readdir inode for %q = %#x, stat inode = %#x", name, got, ino)
		}
		if other, ok := seen[ino]; ok {
			return fmt.Errorf("%q and %q share inode %#x", other, name, ino)
		}
		seen[ino] = name
	}
	return nil
}

func statInoNlink(path string) (uint64, uint32, error) {
	st, err := statOf(path)
	if err != nil {
		return 0, 0, err
	}
	return st.Ino, uint32(st.Nlink), nil
}

// readDirInos returns the inode numbers reported by getdents for dir.
func readDirInos(dir string) (map[string]uint64, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fd := int(f.Fd())
	buf := make([]byte, 8192)
	inos := map[string]uint64{}
	for {
		n, err := unix.Getdents(fd, buf)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			break
		}
		for off := 0; off < n; {
			ino := binary.LittleEndian.Uint64(buf[off:])
			reclen := int(binary.LittleEndian.Uint16(buf[off+16:]))
			if reclen <= 0 || off+reclen > n {
				return nil, fmt.Errorf("bad dirent record in %q", dir)
			}
			nameBytes := buf[off+19 : off+reclen]
			if i := bytes.IndexByte(nameBytes, 0); i >= 0 {
				nameBytes = nameBytes[:i]
			}
			name := string(nameBytes)
			if name != "." && name != ".." {
				inos[name] = ino
			}
			off += reclen
		}
	}
	return inos, nil
}

// utimensatThroughMount checks that explicit timestamp changes reach the
// server, and that setting only one of atime and mtime leaves the other one
// untouched.
func utimensatThroughMount(_ context.Context, env *harness.Env) error {
	path := filepath.Join(env.MountDir, "utimensat.txt")
	if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
		return err
	}
	atime := time.Unix(1_600_000_100, 0)
	mtime := time.Unix(1_700_000_200, 0)
	if err := os.Chtimes(path, atime, mtime); err != nil {
		return err
	}
	st, err := statOf(path)
	if err != nil {
		return err
	}
	if st.Atim.Sec != atime.Unix() {
		return fmt.Errorf("atime after Chtimes = %v, want %v", st.Atim.Sec, atime.Unix())
	}
	if st.Mtim.Sec != mtime.Unix() {
		return fmt.Errorf("mtime after Chtimes = %v, want %v", st.Mtim.Sec, mtime.Unix())
	}

	newMtime := time.Unix(1_710_000_300, 0)
	omit := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, {Sec: newMtime.Unix()}}
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, path, omit, 0); err != nil {
		return err
	}
	st, err = statOf(path)
	if err != nil {
		return err
	}
	if st.Mtim.Sec != newMtime.Unix() {
		return fmt.Errorf("mtime after mtime-only update = %v, want %v", st.Mtim.Sec, newMtime.Unix())
	}
	if st.Atim.Sec != atime.Unix() {
		return fmt.Errorf("atime changed by an mtime-only update: %v, want %v", st.Atim.Sec, atime.Unix())
	}

	newAtime := time.Unix(1_720_000_400, 0)
	omit = []unix.Timespec{{Sec: newAtime.Unix()}, {Nsec: unix.UTIME_OMIT}}
	if err := unix.UtimesNanoAt(unix.AT_FDCWD, path, omit, 0); err != nil {
		return err
	}
	st, err = statOf(path)
	if err != nil {
		return err
	}
	if st.Atim.Sec != newAtime.Unix() {
		return fmt.Errorf("atime after atime-only update = %v, want %v", st.Atim.Sec, newAtime.Unix())
	}
	if st.Mtim.Sec != newMtime.Unix() {
		return fmt.Errorf("mtime changed by an atime-only update: %v, want %v", st.Mtim.Sec, newMtime.Unix())
	}
	return nil
}
