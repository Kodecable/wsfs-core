//go:build linux

package cases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"wsfs-core-mount-blackbox/harness"

	"golang.org/x/sys/unix"
)

func init() {
	register(
		testCase{name: "copy_file_range_offsets", advanced: true, run: copyFileRangeOffsets, verifyStorage: verifyStorageCopyFileRangeOffsets},
		// Based on Linux 7.0.11 source investigation: the Linux kernel routes
		// FICLONE and FICLONERANGE through fs/ioctl.c:ioctl_file_clone ->
		// fs/remap_range.c:vfs_clone_file_range before FUSE_IOCTL. Because
		// fs/fuse/file.c lacks remap_file_range, the VFS returns EOPNOTSUPP and
		// a userspace FUSE server cannot expose reflink.
		// https://sourceforge.net/p/fuse/mailman/fuse-devel/thread/27NkIxkEKMyKyuD7OJPXRpExu4ql7TuTLUxlsI8XTPPuOhEwtiXDJOvSakmxAYai54ekNlmxZt8YvZ3ASPnIce-pK-vZobOZfVBTXhSuSKw%3D%40spawn.link/
		// testCase{name: "reflink_clone_file", advanced: true, run: reflinkCloneFile, verifyStorage: verifyStorageReflinkCloneFile},
		// testCase{name: "reflink_clone_range", advanced: true, run: reflinkCloneRange, verifyStorage: verifyStorageReflinkCloneRange},
		testCase{name: "renameat2_noreplace_exchange", advanced: true, run: renameat2NoReplaceExchange, verifyStorage: verifyStorageRenameat2NoReplaceExchange},
		testCase{name: "fallocate_punch_hole", advanced: true, run: fallocatePunchHole, verifyStorage: verifyStorageFallocatePunchHole},
	)
	// Lock coverage does not depend on caching, so it is registered once.
	cases = append(cases, testCase{name: "ofd_lock_conflict_release", advanced: true, run: ofdLockConflictRelease})
}

func copyFileRangeOffsets(_ context.Context, env *harness.Env) error {
	sourcePath := filepath.Join(env.MountDir, "copy-source.bin")
	destinationPath := filepath.Join(env.MountDir, "copy-destination.bin")
	source := append(bytes.Repeat([]byte("a"), 4096), bytes.Repeat([]byte("b"), 8192)...)
	if err := os.WriteFile(sourcePath, source, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(destinationPath, bytes.Repeat([]byte("z"), 12288), 0o644); err != nil {
		return err
	}

	sourceFile, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer sourceFile.Close()
	destinationFile, err := os.OpenFile(destinationPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer destinationFile.Close()

	sourceOffset := int64(2048)
	destinationOffset := int64(1024)
	const length = 8192
	n, err := unix.CopyFileRange(int(sourceFile.Fd()), &sourceOffset, int(destinationFile.Fd()), &destinationOffset, length, 0)
	if err != nil {
		return fmt.Errorf("copy_file_range: %w", err)
	}
	if n != length || sourceOffset != 2048+length || destinationOffset != 1024+length {
		return fmt.Errorf("copy_file_range result: copied=%d source_offset=%d destination_offset=%d", n, sourceOffset, destinationOffset)
	}

	got, err := os.ReadFile(destinationPath)
	if err != nil {
		return err
	}
	want := bytes.Repeat([]byte("z"), 12288)
	copy(want[1024:1024+length], source[2048:2048+length])
	if !bytes.Equal(got, want) {
		return errors.New("copy_file_range destination content mismatch")
	}
	return nil
}

func verifyStorageCopyFileRangeOffsets(_ context.Context, env *harness.Env) error {
	got, err := readBackendRange(filepath.Join(env.BackendDir, "copy-destination.bin"), 1024, 1024+8192)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, append(bytes.Repeat([]byte("a"), 2048), bytes.Repeat([]byte("b"), 6144)...)) {
		return errors.New("backend copy_file_range content mismatch")
	}
	return nil
}

func reflinkCloneFile(_ context.Context, env *harness.Env) error {
	sourcePath := filepath.Join(env.MountDir, "clone-source.bin")
	destinationPath := filepath.Join(env.MountDir, "clone-destination.bin")
	original := bytes.Repeat([]byte("reflink-data-"), 1024)
	if err := os.WriteFile(sourcePath, original, 0o644); err != nil {
		return err
	}

	sourceFile, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer sourceFile.Close()
	destinationFile, err := os.OpenFile(destinationPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer destinationFile.Close()
	if err := unix.IoctlFileClone(int(destinationFile.Fd()), int(sourceFile.Fd())); err != nil {
		return fmt.Errorf("FICLONE: %w", err)
	}
	mutated := append([]byte(nil), original...)
	copy(mutated, []byte("changed-"))
	if err := os.WriteFile(sourcePath, mutated, 0o644); err != nil {
		return err
	}
	got, err := os.ReadFile(destinationPath)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, original) {
		return errors.New("reflink destination changed after source write")
	}
	return nil
}

func verifyStorageReflinkCloneFile(_ context.Context, env *harness.Env) error {
	sourcePath := filepath.Join(env.BackendDir, "clone-source.bin")
	destinationPath := filepath.Join(env.BackendDir, "clone-destination.bin")
	got, err := os.ReadFile(destinationPath)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, bytes.Repeat([]byte("reflink-data-"), 1024)) {
		return errors.New("backend reflink clone content mismatch")
	}
	return assertSharedExtent(sourcePath, destinationPath, 0, int64(len(got)))
}

func reflinkCloneRange(_ context.Context, env *harness.Env) error {
	sourcePath := filepath.Join(env.MountDir, "clone-range-source.bin")
	destinationPath := filepath.Join(env.MountDir, "clone-range-destination.bin")
	source := append(bytes.Repeat([]byte("a"), 4096), bytes.Repeat([]byte("b"), 4096)...)
	if err := os.WriteFile(sourcePath, source, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(destinationPath, bytes.Repeat([]byte("z"), 12288), 0o644); err != nil {
		return err
	}
	sourceFile, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer sourceFile.Close()
	destinationFile, err := os.OpenFile(destinationPath, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer destinationFile.Close()
	cloneRange := unix.FileCloneRange{Src_fd: int64(sourceFile.Fd()), Src_offset: 4096, Src_length: 4096, Dest_offset: 8192}
	if err := unix.IoctlFileCloneRange(int(destinationFile.Fd()), &cloneRange); err != nil {
		return fmt.Errorf("FICLONERANGE: %w", err)
	}
	got, err := os.ReadFile(destinationPath)
	if err != nil {
		return err
	}
	want := bytes.Repeat([]byte("z"), 12288)
	copy(want[8192:12288], source[4096:8192])
	if !bytes.Equal(got, want) {
		return errors.New("reflink range content mismatch")
	}
	return nil
}

func verifyStorageReflinkCloneRange(_ context.Context, env *harness.Env) error {
	destinationPath := filepath.Join(env.BackendDir, "clone-range-destination.bin")
	got, err := readBackendRange(destinationPath, 8192, 12288)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, bytes.Repeat([]byte("b"), 4096)) {
		return errors.New("backend reflink range content mismatch")
	}
	return assertSharedExtent(filepath.Join(env.BackendDir, "clone-range-source.bin"), destinationPath, 8192, 4096)
}

func renameat2NoReplaceExchange(_ context.Context, env *harness.Env) error {
	firstPath := filepath.Join(env.MountDir, "first.txt")
	secondPath := filepath.Join(env.MountDir, "second.txt")
	if err := os.WriteFile(firstPath, []byte("first"), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(secondPath, []byte("second"), 0o644); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, firstPath, unix.AT_FDCWD, secondPath, unix.RENAME_NOREPLACE); !errors.Is(err, syscall.EEXIST) {
		return fmt.Errorf("RENAME_NOREPLACE existing target: got %v, want EEXIST", err)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, firstPath, unix.AT_FDCWD, secondPath, unix.RENAME_EXCHANGE); err != nil {
		return fmt.Errorf("RENAME_EXCHANGE: %w", err)
	}
	first, err := os.ReadFile(firstPath)
	if err != nil {
		return err
	}
	second, err := os.ReadFile(secondPath)
	if err != nil {
		return err
	}
	if string(first) != "second" || string(second) != "first" {
		return fmt.Errorf("renameat2 exchange mismatch: first=%q second=%q", first, second)
	}
	return nil
}

func verifyStorageRenameat2NoReplaceExchange(_ context.Context, env *harness.Env) error {
	first, err := os.ReadFile(filepath.Join(env.BackendDir, "first.txt"))
	if err != nil {
		return err
	}
	second, err := os.ReadFile(filepath.Join(env.BackendDir, "second.txt"))
	if err != nil {
		return err
	}
	if string(first) != "second" || string(second) != "first" {
		return errors.New("backend renameat2 exchange mismatch")
	}
	return nil
}

func fallocatePunchHole(_ context.Context, env *harness.Env) error {
	path := filepath.Join(env.MountDir, "punch-hole.bin")
	want := append(append(bytes.Repeat([]byte("a"), 4096), bytes.Repeat([]byte("b"), 4096)...), bytes.Repeat([]byte("c"), 4096)...)
	if err := os.WriteFile(path, want, 0o644); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := unix.Fallocate(int(file.Fd()), unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, 4096, 4096); err != nil {
		return fmt.Errorf("punch hole: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != int64(len(want)) {
		return fmt.Errorf("punch hole changed size: got %d want %d", info.Size(), len(want))
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	copy(want[4096:8192], make([]byte, 4096))
	if !bytes.Equal(got, want) {
		first := -1
		for i := 0; i < len(want) && i < len(got); i++ {
			if got[i] != want[i] {
				first = i
				break
			}
		}
		backend, backendErr := os.ReadFile(filepath.Join(env.BackendDir, "punch-hole.bin"))
		backendPunched := backendErr == nil && len(backend) == len(want) && bytes.Equal(backend[4096:8192], make([]byte, 4096))
		mountSize := int64(-1)
		mountData := 0
		if st, statErr := os.Stat(path); statErr == nil {
			mountSize = st.Size()
		}
		if raw, readErr := os.ReadFile(path); readErr == nil {
			mountData = len(raw)
		}
		return fmt.Errorf("punch hole content mismatch read=%d want=%d first_diff=%d size=%d mount_size=%d mount_read=%d backend_len=%d backend_err=%v backend_punched=%v",
			len(got), len(want), first, info.Size(), mountSize, mountData, len(backend), backendErr, backendPunched)
	}
	return nil
}

func verifyStorageFallocatePunchHole(_ context.Context, env *harness.Env) error {
	path := filepath.Join(env.BackendDir, "punch-hole.bin")
	got, err := readBackendRange(path, 4096, 8192)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, make([]byte, 4096)) {
		return errors.New("backend punched range is not zeroed")
	}
	return assertHole(path, 4096, 8192)
}

// x/sys does not expose FIEMAP, so use the stable Linux FS_IOC_FIEMAP ABI.
const (
	fiemapFlagSync     = 0x00000001
	fiemapExtentShared = 0x00002000
	fsIocFiemap        = 0xc020660b
	maxFiemapExtents   = 64
)

type fiemapHeader struct {
	Start         uint64
	Length        uint64
	Flags         uint32
	MappedExtents uint32
	ExtentCount   uint32
	Reserved      uint32
}

type fiemapExtent struct {
	Logical  uint64
	Physical uint64
	Length   uint64
	Reserved [2]uint64
	Flags    uint32
	Padding  [3]uint32
}

func readBackendRange(path string, start, end int) ([]byte, error) {
	got, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if start < 0 || end < start || len(got) < end {
		return nil, fmt.Errorf("backend file %q is too short: got %d bytes, need range [%d,%d)", path, len(got), start, end)
	}
	return got[start:end], nil
}

func assertHole(path string, start, end int64) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	hole, err := unix.Seek(int(file.Fd()), start, unix.SEEK_HOLE)
	if err != nil {
		return fmt.Errorf("seek backend hole: %w", err)
	}
	if hole != start {
		return fmt.Errorf("backend hole starts at %d, want %d", hole, start)
	}
	data, err := unix.Seek(int(file.Fd()), start, unix.SEEK_DATA)
	if err != nil {
		return fmt.Errorf("seek backend data after hole: %w", err)
	}
	if data != end {
		return fmt.Errorf("backend hole ends at %d, want %d", data, end)
	}
	return nil
}

func assertSharedExtent(sourcePath, destinationPath string, start, length int64) error {
	for _, path := range []string{sourcePath, destinationPath} {
		extents, err := fileExtents(path)
		if err != nil {
			return err
		}
		for _, extent := range extents {
			if extent.Flags&fiemapExtentShared != 0 && rangesOverlap(extent.Logical, extent.Length, uint64(start), uint64(length)) {
				return nil
			}
		}
	}
	return fmt.Errorf("backend reflink range [%d,%d) has no shared extent", start, start+length)
}

func fileExtents(path string) ([]fiemapExtent, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	headerSize := int(unsafe.Sizeof(fiemapHeader{}))
	extentSize := int(unsafe.Sizeof(fiemapExtent{}))
	buffer := make([]byte, headerSize+maxFiemapExtents*extentSize)
	header := (*fiemapHeader)(unsafe.Pointer(&buffer[0]))
	header.Length = ^uint64(0)
	header.Flags = fiemapFlagSync
	header.ExtentCount = maxFiemapExtents
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, file.Fd(), uintptr(fsIocFiemap), uintptr(unsafe.Pointer(&buffer[0])))
	if errno != 0 {
		return nil, fmt.Errorf("map backend extents for %q: %w", path, errno)
	}
	if header.MappedExtents > maxFiemapExtents {
		return nil, fmt.Errorf("map backend extents for %q: invalid count %d", path, header.MappedExtents)
	}
	extents := make([]fiemapExtent, header.MappedExtents)
	for i := range extents {
		offset := headerSize + i*extentSize
		extents[i] = *(*fiemapExtent)(unsafe.Pointer(&buffer[offset]))
	}
	return extents, nil
}

func rangesOverlap(leftStart, leftLength, rightStart, rightLength uint64) bool {
	return leftStart < rightStart+rightLength && rightStart < leftStart+leftLength
}

func ofdLockConflictRelease(_ context.Context, env *harness.Env) error {
	path := filepath.Join(env.MountDir, "ofd-lock.txt")
	if err := os.WriteFile(path, []byte("lock target"), 0o644); err != nil {
		return err
	}
	first, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer first.Close()
	second, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer second.Close()

	lock := unix.Flock_t{Type: int16(syscall.F_WRLCK), Whence: int16(unix.SEEK_SET), Start: 0, Len: 1}
	if err := unix.FcntlFlock(first.Fd(), unix.F_OFD_SETLK, &lock); err != nil {
		return fmt.Errorf("set first OFD lock: %w", err)
	}
	probe := unix.Flock_t{Type: int16(syscall.F_WRLCK), Whence: int16(unix.SEEK_SET), Start: 0, Len: 1}
	if err := unix.FcntlFlock(second.Fd(), unix.F_OFD_GETLK, &probe); err != nil {
		return fmt.Errorf("get OFD lock: %w", err)
	}
	if probe.Type != int16(syscall.F_WRLCK) {
		return fmt.Errorf("get OFD lock type: got %d want %d", probe.Type, syscall.F_WRLCK)
	}
	conflict := unix.Flock_t{Type: int16(syscall.F_WRLCK), Whence: int16(unix.SEEK_SET), Start: 0, Len: 1}
	err = unix.FcntlFlock(second.Fd(), unix.F_OFD_SETLK, &conflict)
	if !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EACCES) {
		return fmt.Errorf("conflicting OFD lock: got %v, want EAGAIN or EACCES", err)
	}
	unlock := unix.Flock_t{Type: int16(syscall.F_UNLCK), Whence: int16(unix.SEEK_SET), Start: 0, Len: 1}
	if err := unix.FcntlFlock(first.Fd(), unix.F_OFD_SETLK, &unlock); err != nil {
		return fmt.Errorf("unlock first OFD lock: %w", err)
	}
	if err := unix.FcntlFlock(second.Fd(), unix.F_OFD_SETLK, &conflict); err != nil {
		return fmt.Errorf("set released OFD lock: %w", err)
	}
	return nil
}
