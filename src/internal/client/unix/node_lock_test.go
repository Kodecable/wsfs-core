//go:build linux

package unix

import "testing"

func TestNoteOwner(t *testing.T) {
	n := &fsNode{}
	n.noteOwner(7, 100)
	n.noteOwner(7, 200)
	n.noteOwner(8, 300)

	owners := n.takeOwners(7)
	if len(owners) != 2 {
		t.Fatalf("owners = %v", owners)
	}
	if got := n.takeOwners(7); len(got) != 0 {
		t.Fatalf("owners after take = %v", got)
	}

	n.noteOwner(9, 400)
	n.forgetOwner(9, 400)
	if got := n.takeOwners(9); len(got) != 0 {
		t.Fatalf("forgotten owner still present: %v", got)
	}
	n.forgetOwner(9, 500) // must not panic on an unknown owner
}
