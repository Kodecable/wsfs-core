//go:build windows

package util

import "testing"

func TestWindowsReservedNames(t *testing.T) {
	names := []string{
		"CON", "con", "CON.txt", "CON ", "NUL", "AUX", "PRN",
		"COM1", "COM9", "LPT1", "LPT9", "COM¹", "CONIN$", "CLOCK$",
	}
	for _, name := range names {
		if IsRelPathValid(name) {
			t.Errorf("relative %q accepted", name)
		}
		if IsAbsPathValid("/" + name) {
			t.Errorf("absolute %q accepted", name)
		}
	}

	for _, path := range []string{"a/CON/b", "x/NUL.txt", "LPT1/file"} {
		if IsRelPathValid(path) {
			t.Errorf("relative %q accepted", path)
		}
		if IsAbsPathValid("/" + path) {
			t.Errorf("absolute %q accepted", path)
		}
	}

	for _, name := range []string{"CONSOLE", "COM10", "LPT0", "nul_file", "auxiliary"} {
		if !IsRelPathValid(name) {
			t.Errorf("relative %q rejected", name)
		}
	}
}

func TestWindowsSeparatorsAndStreams(t *testing.T) {
	for _, path := range []string{"a\\b", "..\\x", "\\foo", "a\\..\\b"} {
		if IsRelPathValid(path) {
			t.Errorf("relative %q accepted", path)
		}
	}
	for _, path := range []string{"/a:b", "/a\\b", "/C:/x"} {
		if IsAbsPathValid(path) {
			t.Errorf("absolute %q accepted", path)
		}
	}
}

func TestWindowsRootedRelativeTarget(t *testing.T) {
	root := `C:\mnt\wsfs`
	if _, ok := RelPathUnderRoot(root, `\foo`); ok {
		t.Fatal("rooted path without a volume accepted")
	}
	if rel, ok := RelPathUnderRoot(root, `a\b`); !ok || rel != "a/b" {
		t.Fatalf("relative target = %q, %v; want \"a/b\", true", rel, ok)
	}
	if rel, ok := RelPathUnderRoot(root, `C:\mnt\wsfs\a\b`); !ok || rel != "/a/b" {
		t.Fatalf("absolute target = %q, %v; want \"/a/b\", true", rel, ok)
	}
}
