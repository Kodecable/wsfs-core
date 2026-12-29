package webdav

import (
	"strings"
	"testing"
)

var etagCases = []struct {
	value, current       string
	exists, match, valid bool
}{
	{"*", "", false, false, true},
	{" * ", "", true, true, true},
	{`""`, "", false, false, true},
	{`W/"abc"`, `"abc"`, true, true, true},
	{`"abc"`, `W/"abc"`, true, true, true},
	{`"ABC"`, `"abc"`, true, false, true},
	{`"x", W/"a,b]", "z"`, `"a,b]"`, true, true, true},
	{`,"a",, "b",`, `"b"`, true, true, true},
	{`"a b"`, `"a b"`, true, false, false},
	{`"a", *`, `"a"`, true, false, false},
	{`"a" "b"`, `"a"`, true, false, false},
	{`"a", "unfinished`, `"a"`, true, false, false},
	{`w/"a"`, `"a"`, true, false, false},
	{"", "", false, false, false},
}

func TestMatchETags(t *testing.T) {
	for _, tc := range etagCases {
		match, valid := matchETags(tc.value, tc.current, tc.exists)
		if match != tc.match || valid != tc.valid {
			t.Errorf("matchETags(%q, %q, %t) = (%t, %t), want (%t, %t)", tc.value, tc.current, tc.exists, match, valid, tc.match, tc.valid)
		}
	}
}

func TestScanETag(t *testing.T) {
	for _, tc := range []struct {
		input, tag, rest string
		allowSpace       bool
	}{
		{`W/"abc", "b"`, `"abc"`, `, "b"`, false},
		{`"a,b]"])`, `"a,b]"`, `])`, true},
		{`W/"a b"`, `"a b"`, "", true},
		{`""`, `""`, "", false},
		{"\"\x80\xff\"", "\"\x80\xff\"", "", false},
	} {
		tag, rest := scanETag(tc.input, tc.allowSpace)
		if tag != tc.tag || rest != tc.rest {
			t.Errorf("scanETag(%q) = (%q, %q), want (%q, %q)", tc.input, tag, rest, tc.tag, tc.rest)
		}
	}
	for _, s := range []string{`"x`, `W/abc`, "\"\x00\"", "\"\t\"", "\"\x7f\""} {
		if tag, _ := scanETag(s, true); tag != "" {
			t.Errorf("accepted %q", s)
		}
	}
}

func FuzzETag(f *testing.F) {
	for _, tc := range etagCases {
		f.Add(tc.value)
	}
	for _, s := range []string{`W/"a b"])`, `"a,b]"`, "\"\x7f\"", "\"\xff\""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, value string) {
		tag, rest := scanETag(value, true)
		strict, tail := scanETag(value, false)
		if strings.Contains(tag, " ") {
			if strict != "" {
				t.Fatal("HTTP accepted a space in a quoted tag")
			}
		} else if strict != tag || tail != rest {
			t.Fatal("HTTP and DAV scans differ without a space in the tag")
		}
		if tag != "" {
			if len(rest) >= len(value) || strings.TrimPrefix(value, "W/") != tag+rest {
				t.Fatal("scanner did not consume exactly one entity tag")
			}
			if got, left := scanETag("W/"+tag, true); got != tag || left != "" {
				t.Fatal("weak tag did not round trip")
			}
		}
		match, valid := matchETags(value, `"a"`, true)
		if m, v := matchETags(value, `W/"a"`, true); m != match || v != valid {
			t.Fatal("weak prefix changed the comparison")
		}
		if strict != "" {
			for _, prefix := range []string{"", "W/"} {
				if m, v := matchETags(prefix+strict, strict, true); !m || !v {
					t.Fatalf("scanned tag %q failed to match itself", strict)
				}
			}
		}
	})
}
