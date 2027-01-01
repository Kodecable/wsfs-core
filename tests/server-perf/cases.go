//go:build linux

package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	warmup       = 60 * time.Second
	blockSize    = 4096
	fileSize     = 64 << 20
	blocks       = fileSize / blockSize
	dirEntries   = 16
	statFileSize = 4096
)

// Setup, warmup, measurement and verification share the same session.
// A fixed case supplies a separate callback with no duration argument.
// Run immediately, but count only responses in [start, start+duration).
type period struct {
	start    time.Time
	duration time.Duration
}
type fixture struct {
	pages  int
	open   func(context.Context, *session) error
	verify func(context.Context, *session) (int, error)
	close  func()
}
type timedRun func(context.Context, *session, period) (metrics, error)
type fixedRun func(context.Context, *session) (metrics, error)
type benchmark struct {
	name    string
	prepare func(string) (*fixture, error)
	warm    timedRun
	timed   timedRun
	fixed   fixedRun
}

func timedCase(name string, run timedRun) benchmark {
	return benchmark{name: name, prepare: fileFixture, warm: run, timed: run}
}

func fixedCase(name string, warm timedRun, run fixedRun) benchmark {
	return benchmark{name: name, prepare: fileFixture, warm: warm, fixed: run}
}

func dirCase(name string, depth int) benchmark {
	run := metaWork(readDir, "/dir", depth)
	return benchmark{name: name, prepare: dirFixture, warm: run, timed: run}
}

func statCase(name string, depth int) benchmark {
	run := metaWork(getAttr, "/stat", depth)
	return benchmark{name: name, prepare: statFixture, warm: run, timed: run}
}

var registry = []benchmark{
	timedCase("randread-1", fileWork(readAt, 1)),
	timedCase("randread-16", fileWork(readAt, 16)),
	timedCase("randwrite-1", fileWork(writeAt, 1)),
	timedCase("randwrite-16", fileWork(writeAt, 16)),
	timedCase("seqread-1", fileWork(read, 1)),
	timedCase("seqread-16", fileWork(read, 16)),
	dirCase("readdir-1", 1),
	dirCase("readdir-16", 16),
	statCase("getattr-1", 1),
	statCase("getattr-16", 16),
}

var le = binary.LittleEndian

func fillBlock(p []byte, block int, version uint64) {
	le.PutUint64(p, uint64(block))
	le.PutUint64(p[8:], version)
	le.PutUint64(p[blockSize-8:], ^uint64(block))
}

func prepareFile(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "data"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 1<<20)
	for off := 0; off < fileSize; off += len(buf) {
		for j := 0; j < len(buf); j += blockSize {
			fillBlock(buf[j:], (off+j)/blockSize, 0)
		}
		if _, err = f.Write(buf); err != nil {
			f.Close()
			return nil, err
		}
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func residentPages(f *os.File) (int, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	if info.Size() != fileSize {
		return 0, fmt.Errorf("file size %d, want %d", info.Size(), fileSize)
	}
	m, err := unix.Mmap(int(f.Fd()), 0, fileSize, unix.PROT_READ, unix.MAP_SHARED)
	if err != nil {
		return 0, err
	}
	defer unix.Munmap(m)
	vec := make([]byte, fileSize/os.Getpagesize())
	_, _, errno := unix.Syscall(unix.SYS_MINCORE, uintptr(unsafe.Pointer(&m[0])), uintptr(len(m)), uintptr(unsafe.Pointer(&vec[0])))
	if errno != 0 {
		return 0, errno
	}
	n := 0
	for _, v := range vec {
		n += int(v & 1)
	}
	if n != len(vec) {
		return n, fmt.Errorf("only %d/%d pages resident", n, len(vec))
	}
	return n, nil
}

// Bounded, logarithmic histogram. Keep 7 bits below the leading bit.
type metrics struct {
	elapsed                     time.Duration
	warmSubmitted               uint64
	completed, submitted, bytes uint64
	latency                     [64 * 128]uint64
}

func (m *metrics) record(d time.Duration, n int) {
	ns := uint64(d)
	shift := max(0, bits.Len64(ns)-8)
	m.latency[shift*128+int(ns>>shift)]++
	m.completed++
	m.bytes += uint64(n)
}

func (m *metrics) percentile(permille uint64) float64 {
	need := (m.completed*permille + 999) / 1000
	for i, count := range m.latency {
		if count >= need {
			shift := max(0, i/128-1)
			return float64(uint64(i-shift*128)<<shift) / 1000
		}
		need -= count
	}
	return 0
}

func fileFixture(dir string) (*fixture, error) {
	f, err := prepareFile(dir)
	if err != nil {
		return nil, err
	}
	return &fixture{
		pages: fileSize / os.Getpagesize(),
		open: func(ctx context.Context, s *session) error {
			return s.openFile(ctx, "/data")
		},
		verify: func(ctx context.Context, s *session) (int, error) {
			n, err := residentPages(f)
			if err != nil {
				return n, err
			}
			if err = s.closeFile(ctx); err != nil {
				return n, err
			}
			return n, verifyWrites(f, s.versions)
		},
		close: func() { f.Close() },
	}, nil
}

func prepareDir(dir string) error {
	target := filepath.Join(dir, "dir")
	if err := os.Mkdir(target, 0700); err != nil {
		return err
	}
	for i := range dirEntries {
		name := fmt.Sprintf("file-%02d", i)
		f, err := os.OpenFile(filepath.Join(target, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err = f.Close(); err != nil {
			return err
		}
	}
	return nil
}

func dirFixture(dir string) (*fixture, error) {
	if err := prepareDir(dir); err != nil {
		return nil, err
	}
	return &fixture{}, nil
}

func prepareStatFile(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, "stat"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	var buf [statFileSize]byte
	if _, err = f.Write(buf[:]); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func statFixture(dir string) (*fixture, error) {
	if err := prepareStatFile(dir); err != nil {
		return nil, err
	}
	return &fixture{}, nil
}

func parseDirChunk(p []byte, seen uint16) (uint16, error) {
	for len(p) > 0 {
		if len(p) < 2 {
			return seen, fmt.Errorf("truncated dirent name length")
		}
		nameLen := int(le.Uint16(p))
		if len(p) < 2+nameLen+fileInfoSize {
			return seen, fmt.Errorf("truncated dirent")
		}
		name := p[2 : 2+nameLen]
		fi := p[2+nameLen : 2+nameLen+fileInfoSize]
		p = p[2+nameLen+fileInfoSize:]
		if len(name) != 7 || string(name[:5]) != "file-" {
			return seen, fmt.Errorf("unexpected dirent %q", name)
		}
		d0, d1 := name[5]-'0', name[6]-'0'
		idx := int(d0)*10 + int(d1)
		if d0 > 9 || d1 > 9 || idx >= dirEntries {
			return seen, fmt.Errorf("unexpected dirent %q", name)
		}
		bit := uint16(1) << idx
		if seen&bit != 0 {
			return seen, fmt.Errorf("duplicate dirent %q", name)
		}
		if le.Uint64(fi) != 0 || le.Uint32(fi[8:])&uint32(os.ModeType) != 0 || le.Uint32(fi[13:]) != 1 {
			return seen, fmt.Errorf("unexpected dirent metadata for %q", name)
		}
		seen |= bit
	}
	return seen, nil
}

func validateStatReply(p []byte) error {
	if len(p) != fileInfoSize {
		return fmt.Errorf("invalid getattr length %d, want %d", len(p), fileInfoSize)
	}
	if le.Uint64(p) != statFileSize || le.Uint32(p[8:])&uint32(os.ModeType) != 0 || le.Uint32(p[13:]) != 1 {
		return fmt.Errorf("unexpected getattr metadata")
	}
	return nil
}

type pending struct {
	start   time.Time
	block   int
	version uint64
	entries uint16
	bytes   int
	live    bool
}

type windowIO interface {
	send(context.Context, byte, int, uint64) error
	receive(context.Context) (byte, bool, []byte, error)
	rewind(context.Context) error
}

// Refill the completed mark immediately, independent of response order.
// Stop submitting at the deadline. Validate late responses without counting them.
func slide(ctx context.Context, w windowIO, op byte, depth int, measurement period, versions []uint64, now func() time.Time) (metrics, error) {
	var m metrics
	slots := make([]pending, depth)
	var seen [blocks]bool
	seed := uint64(987654321)
	next, active := 0, 0
	end := measurement.start.Add(measurement.duration)
	m.elapsed = measurement.duration
	issue := func(mark int) error {
		b := 0
		switch op {
		case read:
			b = next
			next++
		case readAt, writeAt:
			for {
				seed ^= seed << 13
				seed ^= seed >> 7
				seed ^= seed << 17
				b = int(seed % blocks)
				if op != writeAt || !seen[b] {
					break
				}
			}
		}
		var version uint64
		if op == writeAt {
			seen[b] = true
			version = versions[b] + 1
		}
		slots[mark] = pending{start: now(), block: b, version: version, live: true}
		if err := w.send(ctx, byte(mark), b, version); err != nil {
			return err
		}
		active++
		if slots[mark].start.Before(measurement.start) {
			m.warmSubmitted++
		} else {
			m.submitted++
		}
		return nil
	}
	for {
		for i := range slots {
			if !now().Before(end) {
				break
			}
			if err := issue(i); err != nil {
				return m, err
			}
		}
		for active > 0 {
			mark, partial, p, err := w.receive(ctx)
			if err != nil {
				return m, err
			}
			done := now()
			if int(mark) >= depth || !slots[mark].live {
				return m, fmt.Errorf("unexpected mark %d", mark)
			}
			slot := &slots[mark]
			nbytes := blockSize
			if op == readDir {
				slot.entries, err = parseDirChunk(p, slot.entries)
				if err != nil {
					return m, err
				}
				slot.bytes += len(p)
				if partial {
					continue
				}
				if slot.entries != (1<<dirEntries)-1 {
					return m, fmt.Errorf("incomplete readdir mask %#x", slot.entries)
				}
				nbytes = slot.bytes
			} else {
				if partial {
					return m, fmt.Errorf("unexpected partial reply for op %d", op)
				}
				switch op {
				case writeAt:
					if len(p) != 8 || le.Uint64(p) != blockSize {
						return m, fmt.Errorf("short write at block %d", slot.block)
					}
					versions[slot.block] = slot.version
					seen[slot.block] = false
				case getAttr:
					if err := validateStatReply(p); err != nil {
						return m, err
					}
					nbytes = len(p)
				default:
					if len(p) != blockSize {
						return m, fmt.Errorf("short read: %d bytes", len(p))
					}
					b := le.Uint64(p)
					if b >= blocks || le.Uint64(p[blockSize-8:]) != ^b || le.Uint64(p[8:]) != 0 {
						return m, fmt.Errorf("bad block %d", b)
					}
					if op == read {
						// Concurrent shared-offset reads can complete in any order.
						if seen[b] || b >= uint64(next) {
							return m, fmt.Errorf("unexpected sequential block %d", b)
						}
						seen[b] = true
					} else if int(b) != slot.block {
						return m, fmt.Errorf("got block %d, want %d", b, slot.block)
					}
				}
			}
			slot.live = false
			active--
			if done.Before(end) {
				if !done.Before(measurement.start) {
					m.record(done.Sub(slot.start), nbytes)
				}
				if op != read || next < blocks {
					if err := issue(int(mark)); err != nil {
						return m, err
					}
				}
			}
		}
		if op != read || next != blocks || !now().Before(end) {
			break
		}
		if err := w.rewind(ctx); err != nil {
			return m, err
		}
		clear(seen[:])
		next = 0
	}
	return m, nil
}

func fileWork(op byte, depth int) timedRun {
	return func(ctx context.Context, s *session, d period) (metrics, error) {
		s.op = op
		if op == read {
			if err := s.rewind(ctx); err != nil {
				return metrics{}, err
			}
		}
		if op == writeAt && s.versions == nil {
			s.versions = make([]uint64, blocks)
		}
		return slide(ctx, s, op, depth, d, s.versions, time.Now)
	}
}

func metaWork(op byte, path string, depth int) timedRun {
	return func(ctx context.Context, s *session, d period) (metrics, error) {
		s.op = op
		s.path = path
		return slide(ctx, s, op, depth, d, nil, time.Now)
	}
}

func verifyWrites(f *os.File, versions []uint64) error {
	if versions == nil {
		return nil
	}
	buf := make([]byte, blockSize)
	for i, v := range versions {
		if _, err := f.ReadAt(buf, int64(i*blockSize)); err != nil {
			return err
		}
		if le.Uint64(buf) != uint64(i) || le.Uint64(buf[8:]) != v || le.Uint64(buf[blockSize-8:]) != ^uint64(i) {
			return fmt.Errorf("write verification failed for block %d, expected version %d", i, v)
		}
	}
	return nil
}
