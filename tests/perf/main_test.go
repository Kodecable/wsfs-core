//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseBytes(t *testing.T) {
	tests := []struct {
		input string
		want  int64
	}{
		{input: "1", want: 1},
		{input: "1B", want: 1},
		{input: "2KiB", want: 2 << 10},
		{input: "3MiB", want: 3 << 20},
		{input: "4GiB", want: 4 << 30},
		{input: "1TiB", want: 1 << 40},
	}
	for _, test := range tests {
		got, err := parseBytes(test.input)
		if err != nil || got != test.want {
			t.Errorf("parseBytes(%q) = %d, %v; want %d, nil", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"", "0", "-1", "1Gi", "999999999999TiB"} {
		if _, err := parseBytes(input); err == nil {
			t.Errorf("parseBytes(%q) unexpectedly succeeded", input)
		}
	}
}

func TestParseModes(t *testing.T) {
	got, err := parseModes("upload, download,upload")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "upload" || got[1] != "download" {
		t.Fatalf("parseModes returned %#v", got)
	}
	if _, err := parseModes("upload,random"); err == nil {
		t.Fatal("parseModes accepted unsupported mode")
	}
}

func TestReadProcStatusKiB(t *testing.T) {
	root := t.TempDir()
	pid := 123
	procDir := filepath.Join(root, "123")
	if err := os.MkdirAll(procDir, 0o755); err != nil {
		t.Fatal(err)
	}
	status := "Name:\twsfs\nVmRSS:\t   123 kB\nVmHWM:\t456 kB\n"
	if err := os.WriteFile(filepath.Join(procDir, "status"), []byte(status), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := readProcStatusKiBFrom(root, pid, "VmRSS")
	if err != nil || got != 123 {
		t.Fatalf("VmRSS = %d, %v; want 123, nil", got, err)
	}
	got, err = readProcStatusKiBFrom(root, pid, "VmHWM")
	if err != nil || got != 456 {
		t.Fatalf("VmHWM = %d, %v; want 456, nil", got, err)
	}
	if _, err := readProcStatusKiBFrom(root, pid, "VmSize"); err == nil {
		t.Fatal("missing status key unexpectedly succeeded")
	}
}
