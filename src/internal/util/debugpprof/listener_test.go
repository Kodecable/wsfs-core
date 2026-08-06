package debugpprof

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMuxServesHeapProfile(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/debug/pprof/heap", nil)
	rsp := httptest.NewRecorder()
	newMux().ServeHTTP(rsp, req)

	if rsp.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rsp.Code, http.StatusOK)
	}
	if _, err := io.Copy(io.Discard, rsp.Result().Body); err != nil {
		t.Fatal(err)
	}
}

func TestStartRejectsEmptyAddress(t *testing.T) {
	if _, err := Start(""); err == nil {
		t.Fatal("Start accepted an empty address")
	}
}
