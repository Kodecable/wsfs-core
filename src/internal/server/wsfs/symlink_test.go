package wsfs

import "testing"

func TestIsSymlinkTargetValid(t *testing.T) {
	valid := []string{
		"/",
		"/a",
		"/a/b",
		"/a/",
		"a",
		"a/b",
		"a/",
	}
	for _, target := range valid {
		if !isSymlinkTargetValid(target) {
			t.Errorf("target %q rejected", target)
		}
	}

	invalid := []string{
		"",
		"//",
		"/a//b",
		"a//b",
		".",
		"..",
		"./a",
		"../a",
		"a/./b",
		"a/../b",
		"/a/./b",
		"/a/../b",
		"/a/..",
	}
	for _, target := range invalid {
		if isSymlinkTargetValid(target) {
			t.Errorf("target %q accepted", target)
		}
	}
}
