//go:build linux

package main

import "testing"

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
