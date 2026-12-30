package webdav

import (
	"strings"
	"testing"

	"wsfs-core/internal/server/config"
)

func TestDisableRecursiveOperations(t *testing.T) {
	send, _ := webdavTestClient(t, config.Webdav{Enable: true, DisableRecursiveOperations: true})
	send("MKCOL", "/empty", "", 201)
	send("MKCOL", "/tree", "", 201)
	send("PUT", "/tree/child", "keep", 201)
	send("PUT", "/file", "new", 201)
	send("PUT", "/target", "old", 201)

	allow := send("OPTIONS", "/tree/", "", 200).Header().Get("Allow")
	if strings.Contains(allow, "COPY") || !strings.Contains(allow, "MOVE") {
		t.Fatalf("directory Allow = %q", allow)
	}
	send("DELETE", "/tree/", "", 403)
	send("COPY", "/tree", "", 403, "Destination", "/new")
	send("COPY", "/empty/", "", 403, "Destination", "/new/", "Depth", "0")
	send("COPY", "/tree/", "", 403, "Destination", "/target")
	send("MOVE", "/tree/", "", 403, "Destination", "/target")
	send("MOVE", "/empty", "", 403, "Destination", "/tree/")
	send("MOVE", "/tree", "", 403, "Destination", "/empty")
	for _, method := range []string{"COPY", "MOVE"} {
		send(method, "/file", "", 403, "Destination", "/empty")
		send(method, "/file", "", 403, "Destination", "/tree/", "Overwrite", "T")
		send(method, "/file", "", 412, "Destination", "/tree", "Overwrite", "F")
	}
	checkFile := func(name, want string) {
		t.Helper()
		if got := send("GET", name, "", 200).Body.String(); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	checkFile("/tree/child", "keep")
	checkFile("/target", "old")
	checkFile("/file", "new")
	send("PROPFIND", "/new", "", 404, "Depth", "0")

	send("MOVE", "/tree/", "", 201, "Destination", "/renamed/")
	checkFile("/renamed/child", "keep")
	send("MOVE", "/empty", "", 201, "Destination", "/tree")
	send("DELETE", "/tree", "", 204)
	send("COPY", "/file", "", 204, "Destination", "/target")
	checkFile("/target", "new")
	send("MOVE", "/target", "", 204, "Destination", "/file")
	checkFile("/file", "new")
	send("DELETE", "/file", "", 204)
}

func TestRecursiveOperationsByDefault(t *testing.T) {
	send, _ := webdavTestClient(t, config.Default.Webdav)
	send("MKCOL", "/tree", "", 201)
	send("PUT", "/tree/child", "keep", 201)
	send("COPY", "/tree", "", 201, "Destination", "/copy")
	send("GET", "/copy/child", "", 200)
	send("MOVE", "/copy", "", 204, "Destination", "/tree")
	send("DELETE", "/tree", "", 204)
}
