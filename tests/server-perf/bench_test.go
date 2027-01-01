//go:build linux

package main

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestSelection(t *testing.T) {
	all, err := selectCases("", time.Second)
	if err != nil || len(all) != 6 || warmup != 60*time.Second {
		t.Fatalf("registry: %d %v", len(all), err)
	}
	old := registry
	defer func() { registry = old }()
	registry = append(registry, fixedCase("fixed", all[0].warm, func(context.Context, *session) (metrics, error) { return metrics{}, nil }))
	got, err := selectCases("randread-1=125ms,fixed,seqread-16", time.Minute)
	if err != nil || len(got) != 3 || got[0].duration != 125*time.Millisecond || got[1].duration != 0 || got[2].duration != time.Minute {
		t.Fatalf("duration override: %v %v", got, err)
	}
	for _, bad := range []string{"fixed=1s", "randread-1=0s", "seqread-1=-1s", "unknown"} {
		if _, err := selectCases(bad, time.Second); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestLatencyPermille(t *testing.T) {
	var m metrics
	for i := 1; i <= 1000; i++ {
		m.record(time.Duration(i)*time.Microsecond, blockSize)
	}
	for _, p := range []uint64{500, 950, 990, 999} {
		if got := m.percentile(p); got > float64(p) || got < float64(p)*0.992 {
			t.Errorf("p%d/1000 = %f us", p, got)
		}
	}
}

// Complete requests out of order, advancing simulated time only on replies.
type fakeIO struct {
	t                              *testing.T
	now                            time.Time
	live                           map[byte]int
	sent, received, rewinds, depth int
	op                             byte
	data                           [blockSize]byte
	corrupt                        bool
}

func (f *fakeIO) send(_ context.Context, mark byte, b int, v uint64) error {
	if _, ok := f.live[mark]; ok || len(f.live) >= f.depth {
		f.t.Fatal("mark reused or depth exceeded")
	}
	if f.op == writeAt {
		if v == 0 {
			f.t.Fatal("missing version")
		}
		for _, other := range f.live {
			if other == b {
				f.t.Fatal("overlapping writes")
			}
		}
	}
	if f.op == read && b != f.sent%blocks {
		f.t.Fatal("wrong sequential index")
	}
	f.live[mark] = b
	f.sent++
	return nil
}

func (f *fakeIO) receive(context.Context) (byte, []byte, error) {
	if f.received < 100 && len(f.live) != f.depth {
		f.t.Fatal("window not refilled")
	}
	mark := byte((f.received + 5) % f.depth)
	b, ok := f.live[mark]
	if !ok {
		f.t.Fatal("unexpected mark schedule")
	}
	delete(f.live, mark)
	f.received++
	f.now = f.now.Add(time.Microsecond)
	if f.corrupt {
		return mark, nil, nil
	}
	if f.op == writeAt {
		le.PutUint64(f.data[:], blockSize)
		return mark, f.data[:8], nil
	}
	fillBlock(f.data[:], b, 0)
	return mark, f.data[:], nil
}

func (f *fakeIO) rewind(context.Context) error {
	if len(f.live) != 0 || f.sent%blocks != 0 {
		f.t.Fatal("premature rewind")
	}
	f.rewinds++
	return nil
}

func TestSlidingWindow(t *testing.T) {
	for _, op := range []byte{readAt, writeAt, read} {
		for _, depth := range []int{1, 16} {
			f := &fakeIO{t: t, op: op, depth: depth, live: map[byte]int{}}
			versions := make([]uint64, blocks)
			const duration = (blocks + 101) * time.Microsecond
			m, err := slide(t.Context(), f, op, depth, period{f.now, duration}, versions, func() time.Time { return f.now })
			if err != nil {
				t.Fatal(err)
			}
			if m.elapsed != duration || m.completed != blocks+100 || m.submitted != m.completed+uint64(depth) || m.bytes != m.completed*blockSize || len(f.live) != 0 || f.sent != f.received {
				t.Fatalf("op %d d%d submitted %d completed %d live %d", op, depth, m.submitted, m.completed, len(f.live))
			}
			if op == read && f.rewinds != 1 {
				t.Fatal("missing rewind")
			}
			if op == writeAt {
				var total uint64
				for _, v := range versions {
					total += v
				}
				if total != m.submitted {
					t.Fatal("lost write")
				}
			}
			f = &fakeIO{t: t, op: op, depth: depth, live: map[byte]int{}, corrupt: true}
			if _, err := slide(t.Context(), f, op, depth, period{f.now, time.Second}, versions, func() time.Time { return f.now }); err == nil {
				t.Fatal("accepted short reply")
			}
		}
	}
}

func TestSampling(t *testing.T) {
	finish := monitor(os.Getpid(), 100, time.Now())
	samples, err := finish()
	if err != nil || len(samples) < 2 || samples[0].Threads == 0 {
		t.Fatalf("samples %v %v", samples, err)
	}
}

func TestFileFixture(t *testing.T) {
	f, err := prepareFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if n, err := residentPages(f); err != nil || n != fileSize/os.Getpagesize() {
		t.Fatalf("resident pages: %d %v", n, err)
	}
	versions := make([]uint64, blocks)
	var buf [blockSize]byte
	fillBlock(buf[:], 17, 1)
	if _, err := f.WriteAt(buf[:], 17*blockSize); err != nil {
		t.Fatal(err)
	}
	if err := verifyWrites(f, versions); err == nil {
		t.Fatal("accepted wrong block version")
	}
	versions[17] = 1
	if err := verifyWrites(f, versions); err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(fileSize - blockSize); err != nil {
		t.Fatal(err)
	}
	if _, err := residentPages(f); err == nil {
		t.Fatal("accepted truncated file")
	}
}

func TestAffinity(t *testing.T) {
	server, client, err := affinity("", "")
	if err != nil || server.Count() == 0 || client.Count() != 1 {
		t.Fatalf("auto affinity: %v", err)
	}
	if _, _, err := affinity(list(client), list(client)); err == nil {
		t.Fatal("accepted overlapping CPU sets")
	}
	set, err := parseCPUs("0-2,4")
	if err != nil || list(set) != "0,1,2,4" {
		t.Fatalf("parsed %s %v", list(set), err)
	}
}

// At t=50us the queue must still be full. The first measured reply was
// issued during warmup, and its latency includes time spent before t=50us.
func TestContinuousWarmup(t *testing.T) {
	for _, op := range []byte{readAt, writeAt, read} {
		for _, depth := range []int{1, 16} {
			f := &fakeIO{t: t, op: op, depth: depth, live: map[byte]int{}}
			window := period{start: f.now.Add(50 * time.Microsecond), duration: 100 * time.Microsecond}
			m, err := slide(t.Context(), f, op, depth, window, make([]uint64, blocks), func() time.Time { return f.now })
			if err != nil {
				t.Fatal(err)
			}
			if m.warmSubmitted != 49+uint64(depth) || m.submitted != 100 || m.completed != 100 || f.rewinds != 0 || len(f.live) != 0 {
				t.Fatalf("op %d depth %d warm=%d submitted=%d completed=%d rewinds=%d live=%d", op, depth, m.warmSubmitted, m.submitted, m.completed, f.rewinds, len(f.live))
			}
			if m.percentile(1) != float64(depth) {
				t.Fatalf("cross-boundary latency %v", m.percentile(1))
			}
		}
	}
}

func TestCancelWarmupSampling(t *testing.T) {
	finish := monitor(os.Getpid(), 100, time.Now().Add(time.Minute))
	if samples, err := finish(); err == nil || len(samples) != 0 {
		t.Fatalf("sampled during warmup: %v %v", samples, err)
	}
}
