// Copyright 2014 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in LICENSE.golang.

package webdav

import (
	"net/http"
	"strings"
	"testing"
)

// Inputs adapted from golang.org/x/net/webdav/if_test.go. WSFS has no
// active lock tokens. A zero status means that the request may proceed.
var rfc4918If = []struct {
	section, host, value string
	want                 int
}{
	{"7.5.1", "www.example.com", `<http://www.example.com/users/f/fielding/index.html> (<urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6>)`, http.StatusPreconditionFailed},
	{"7.5.2 #1", "example.com", `(<urn:uuid:150852e2-3847-42d5-8cbe-0f4f296f26cf>)`, http.StatusPreconditionFailed},
	{"7.5.2 #2", "example.com", `<http://example.com/locked/> (<urn:uuid:150852e2-3847-42d5-8cbe-0f4f296f26cf>)`, http.StatusPreconditionFailed},
	{"7.5.2 #3", "example.com", `<http://example.com/locked/member> (<urn:uuid:150852e2-3847-42d5-8cbe-0f4f296f26cf>)`, http.StatusPreconditionFailed},
	{"9.9.6", "example.com", `(<urn:uuid:fe184f2e-6eec-41d0-c765-01adc56e6bb4>) (<urn:uuid:e454f3f3-acdc-452a-56c7-00a5c91e4b77>)`, http.StatusPreconditionFailed},
	{"9.10.8", "example.com", `(<urn:uuid:e71d4fae-5dec-22d6-fea5-00a0c91e6be4>)`, http.StatusPreconditionFailed},
	{"10.4.6", "example.com", `(<urn:uuid:181d4fae-7d8c-11d0-a765-00a0c91e6bf2> ["I am an ETag"]) (["I am another ETag"])`, http.StatusPreconditionFailed},
	{"10.4.7", "example.com", `(Not <urn:uuid:181d4fae-7d8c-11d0-a765-00a0c91e6bf2> <urn:uuid:58f202ac-22cf-11d1-b12d-002035b29092>)`, http.StatusPreconditionFailed},
	{"10.4.8", "example.com", `(<urn:uuid:181d4fae-7d8c-11d0-a765-00a0c91e6bf2>) (Not <DAV:no-lock>)`, 0},
	{"10.4.9", "example.com", `</resource1> (<urn:uuid:181d4fae-7d8c-11d0-a765-00a0c91e6bf2> [W/"A weak ETag"]) (["strong ETag"])`, http.StatusPreconditionFailed},
	{"10.4.10", "www.example.com", `<http://www.example.com/specs/> (<urn:uuid:181d4fae-7d8c-11d0-a765-00a0c91e6bf2>)`, http.StatusPreconditionFailed},
	{"10.4.11 #1", "example.com", `</specs/rfc2518.doc> (["4217"])`, http.StatusPreconditionFailed},
	{"10.4.11 #2", "example.com", `</specs/rfc2518.doc> (Not ["4217"])`, 0},
}

var invalidIf = []string{
	``,
	`foobar`,
	`()`,
	`(a) (b c) () (d)`,
	`<foo>`,
	`<foo> <bar> (a)`,
	`<foo> (a) (b) <bar>`,
	`(a) (b) <foo> (c)`,
	`(a`,
	`([b`,
	`(Not a`,
	`(Not Not a)`,
	// WSFS requires angle brackets around tokens and quotes around ETags.
	`(a)`,
	`([a])`,
	`(Not a Not b Not [d])`,
	`(a) (b)`,
	`(Not a) (Not b)`,
	// Exercise broken delimiters independently of the shorthand above.
	"(Not <DAV:no-lock>) ()", "(Not <DAV:no-lock>) </b> ([\"b\"])",
	"(Not Not <DAV:no-lock>)", "(<DAV:no-lock>", "(<DAV:no-lock)",
	"(<>)", "(<relative>)", "(<urn:bad token>)", "(<urn:bad%>)", "</bad%> (Not <DAV:no-lock>)",
	"(Not)", `(["unfinished])`, `(["a")`, "([\"a\tb\"])",
	"<http://[invalid/a> (Not <DAV:no-lock>)",
	"</b>", "</a> </b> (Not <DAV:no-lock>)", "</../x> (Not <DAV:no-lock>)",
	"<http://other.example/b> (Not <DAV:no-lock>)",
}

func testIfTag(path string) (string, int) {
	switch path {
	case "/a":
		return `W/"a"`, 0
	case "/b":
		return `"b"`, 0
	default:
		return "", 0
	}
}

func TestDAVIfRFC4918(t *testing.T) {
	for _, tc := range rfc4918If {
		t.Run(tc.section, func(t *testing.T) {
			if got := evaluateDAVIf(tc.value, tc.host, "/a", testIfTag); got != tc.want {
				t.Fatalf("If %q: got %d, want %d", tc.value, got, tc.want)
			}
		})
	}
}

func TestInvalidDAVIf(t *testing.T) {
	for _, value := range invalidIf {
		if got := evaluateDAVIf(value, "example.com", "/a", testIfTag); got != http.StatusBadRequest {
			t.Errorf("If %q: got %d, want 400", value, got)
		}
	}
}

func TestDAVIfLookupError(t *testing.T) {
	lookup := func(path string) (string, int) {
		if path == "/private" {
			return "", http.StatusForbidden
		}
		return testIfTag(path)
	}
	got := evaluateDAVIf(`</private> (Not ["a"])`, "example.com", "/a", lookup)
	if got != http.StatusForbidden {
		t.Fatalf("lookup error became status %d", got)
	}
}

func FuzzDAVIf(f *testing.F) {
	for _, tc := range rfc4918If {
		f.Add(tc.host, tc.value)
	}
	for _, value := range invalidIf {
		f.Add("example.com", value)
	}
	for _, value := range []string{`(["a"])`, `(Not [W/"a b"])`, `(["a]b"]) (Not <DAV:no-lock>)`, `</a> (["b"]) </b> (["b"])`} {
		f.Add("example.com", value)
	}
	f.Fuzz(func(t *testing.T, host, value string) {
		evaluate := func(s string) int { return evaluateDAVIf(s, host, "/a", testIfTag) }
		got := evaluate(value)
		if got != evaluate(value) {
			t.Fatal("inconsistent result for the same resources")
		}
		switch got {
		case 0, http.StatusPreconditionFailed:
			value = strings.TrimSpace(value)
			// A valid alternative must match even when the preceding list failed.
			if evaluate(value+" (Not <DAV:no-lock>)") != 0 {
				t.Fatal("unmatched negated lock token")
			}
			// A successful alternative cannot hide a syntax error later in the header.
			if evaluate(value+" (Not <DAV:no-lock>) ()") != http.StatusBadRequest {
				t.Fatal("accepted an empty list")
			}
		case http.StatusBadRequest:
		default:
			t.Fatalf("unexpected status %d", got)
		}
	})
}
