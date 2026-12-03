package util

import "testing"

func TestIsAbsPathValid(t *testing.T) {
	cases := map[string]bool{
		"/":        true,
		"/a":       true,
		"/a/b":     true,
		"/a/":      true,
		"":         false,
		"a":        false,
		"//":       false,
		"/a//b":    false,
		"/.":       false,
		"/./a":     false,
		"/a/./b":   false,
		"/..":      false,
		"/../a":    false,
		"/a/../b":  false,
		"/a/..":    false,
		"/a/../":   false,
		"/a/b/../": false,
	}
	for in, want := range cases {
		if got := IsAbsPathValid(in); got != want {
			t.Errorf("IsAbsPathValid(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestIsRelPathValid(t *testing.T) {
	cases := map[string]bool{
		"a":       true,
		"a/b":     true,
		"a/":      true,
		"a/b/":    true,
		"":        false,
		"/a":      false,
		"//":      false,
		"a//b":    false,
		".":       false,
		"..":      false,
		"./a":     false,
		"../a":    false,
		"a/./b":   false,
		"a/../b":  false,
		"a/..":    false,
		"a/../":   false,
		"a/b/../": false,
	}
	for in, want := range cases {
		if got := IsRelPathValid(in); got != want {
			t.Errorf("IsRelPathValid(%q) = %v, want %v", in, got, want)
		}
	}
}
