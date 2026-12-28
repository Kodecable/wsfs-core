package templates

import (
	"strings"
	"testing"
)

func TestListWithoutScripts(t *testing.T) {
	files := []FileInfo{
		{Name: "src", IsDir: true},
		{Name: "a #?%.txt", Size: 4096},
		{Name: "notes:2026"},
	}
	for _, readOnly := range []bool{true, false} {
		html := List("cache", []string{"", "dir1", "dir2"}, files, false, false, false, false, readOnly)
		for _, want := range []string{
			`<a href="/">/</a><a href="../">dir1</a>/<a href="">dir2</a>/`,
			`href="src/">src/</a>`,
			`href="a%20%23%3F%25.txt">a #?%.txt</a>`,
			`href="./notes:2026"`,
			`title="4096 Byte(s)"`,
			`/js/main.js?webui-assets=cache`,
			`/js/list.js?webui-assets=cache`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("missing %q in listing", want)
			}
		}
		if strings.Contains(html, "data-readonly") != readOnly {
			t.Errorf("wrong read-only state for readOnly=%t", readOnly)
		}
		if strings.Contains(html, "<button") || strings.Contains(html, "<dialog") {
			t.Error("script-only controls in the server-rendered listing")
		}
	}
}

func TestDirectorySlashAndEscaping(t *testing.T) {
	files := []FileInfo{{Name: "a&amp;b", IsDir: true}, {Name: "c&copy;.txt"}}
	for _, hide := range []bool{false, true} {
		html := List("cache", []string{"", "parent"}, files, false, hide, false, false, false)
		label := "a&amp;amp;b/"
		if hide {
			label = "a&amp;amp;b"
		}
		for _, want := range []string{
			`href="a&amp;amp;b/">` + label + `</a>`,
			`href="c&amp;copy;.txt">c&amp;copy;.txt</a>`,
			`href="">parent</a>/`,
		} {
			if !strings.Contains(html, want) {
				t.Errorf("HideDirSlash=%t: missing %q", hide, want)
			}
		}
	}
}

func TestEmptyDirectory(t *testing.T) {
	const hint = `<tr class="empty"><td colspan="3" data-t>Empty directory</td></tr>`
	for _, tc := range []struct {
		files []FileInfo
		empty bool
	}{
		{nil, true},
		{[]FileInfo{{Name: "file"}}, false},
	} {
		html := List("cache", []string{""}, tc.files, false, false, false, false, false)
		if strings.Contains(html, hint) != tc.empty {
			t.Errorf("unexpected empty directory hint for %d files", len(tc.files))
		}
	}
}

func TestErrorWithoutScripts(t *testing.T) {
	html := Error("cache", 404, "Not found", false, false)
	if !strings.Contains(html, "<dialog open") || !strings.Contains(html, "Not found") {
		t.Error("error dialog must be visible before scripts run")
	}
	if !strings.Contains(html, `<a href="/"`) || !strings.Contains(html, "Return to root") {
		t.Error("missing link back to the root")
	}
	if !strings.Contains(html, "/js/main.js?webui-assets=cache") || strings.Contains(html, "/js/list.js") {
		t.Error("error page should load only the shared script")
	}
}
