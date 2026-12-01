// Package lockstate tracks the locks of one owner on one file following the
// rules of the WSFS lock commands: locks of the same owner replace and merge
// with each other, and an unlock removes the covered ranges from that owner.
//
// The tracker is a client-side convenience only. It never decides conflicts;
// the server does that. It exists so that a mount can fill in the owner of a
// reported conflict and release the owners of a closed descriptor.
package lockstate

import (
	"sort"
	"sync"

	"wsfs-core/internal/share/wsfsprotocol"
)

// Range is a byte range lock. End is exclusive; ^uint64(0) means the end of the
// file.
type Range struct {
	Type  uint8
	Start uint64
	End   uint64
}

// Tracker holds the ranges of every owner on one file.
type Tracker struct {
	mu     sync.Mutex
	owners map[uint64]*ownerState
}

type ownerState struct {
	pid    uint32
	ranges []Range
}

func New() *Tracker {
	return &Tracker{owners: make(map[uint64]*ownerState)}
}

// Apply applies one lock request of one owner. A lock replaces the overlapping
// part of the owner's ranges and merges with adjacent ranges of the same type;
// an unlock removes the covered part.
func (t *Tracker) Apply(owner uint64, pid uint32, typ uint8, start, end uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()

	o := t.owners[owner]
	if typ == wsfsprotocol.FILELOCK_UNLOCK {
		if o == nil {
			return
		}
		o.ranges = remove(o.ranges, start, end)
		if len(o.ranges) == 0 {
			delete(t.owners, owner)
			return
		}
		o.pid = pid
		return
	}

	if o == nil {
		o = &ownerState{}
		t.owners[owner] = o
	}
	o.pid = pid
	o.ranges = insert(o.ranges, Range{Type: typ, Start: start, End: end})
}

// Release drops every range of one owner.
func (t *Tracker) Release(owner uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.owners, owner)
}

// Owners returns the owners that currently hold at least one range.
func (t *Tracker) Owners() []uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]uint64, 0, len(t.owners))
	for owner := range t.owners {
		out = append(out, owner)
	}
	return out
}

// Match reports the pid of the only owner that holds exactly this range with
// this type. It reports false when no owner matches or when several do.
func (t *Tracker) Match(typ uint8, start, end uint64) (pid uint32, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var found bool
	for _, o := range t.owners {
		for _, r := range o.ranges {
			if r.Type != typ || r.Start != start || r.End != end {
				continue
			}
			if found {
				return 0, false
			}
			found = true
			pid = o.pid
		}
	}
	return pid, found
}

// HasOwner reports whether the owner holds at least one range.
func (t *Tracker) HasOwner(owner uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.owners[owner] != nil
}

// Empty reports whether no owner holds a range.
func (t *Tracker) Empty() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.owners) == 0
}

func overlaps(r Range, start, end uint64) bool {
	return r.Start < end && start < r.End
}

// insert replaces the covered part of the owner's ranges with r and merges
// adjacent ranges of the same type.
func insert(ranges []Range, r Range) []Range {
	out := make([]Range, 0, len(ranges)+2)
	for _, old := range ranges {
		if !overlaps(old, r.Start, r.End) {
			out = append(out, old)
			continue
		}
		if old.Start < r.Start {
			out = append(out, Range{Type: old.Type, Start: old.Start, End: r.Start})
		}
		if old.End > r.End {
			out = append(out, Range{Type: old.Type, Start: r.End, End: old.End})
		}
	}
	out = append(out, r)
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })

	merged := out[:0]
	for _, cur := range out {
		if n := len(merged); n > 0 && merged[n-1].Type == cur.Type && merged[n-1].End == cur.Start {
			merged[n-1].End = cur.End
			continue
		}
		merged = append(merged, cur)
	}
	return merged
}

// remove cuts [start, end) out of ranges.
func remove(ranges []Range, start, end uint64) []Range {
	out := make([]Range, 0, len(ranges))
	for _, r := range ranges {
		if !overlaps(r, start, end) {
			out = append(out, r)
			continue
		}
		if r.Start < start {
			out = append(out, Range{Type: r.Type, Start: r.Start, End: start})
		}
		if r.End > end {
			out = append(out, Range{Type: r.Type, Start: end, End: r.End})
		}
	}
	return out
}
