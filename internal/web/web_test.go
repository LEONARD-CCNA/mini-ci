package web

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LEONARD-CCNA/mini-ci/internal/store"
)

func TestPages(t *testing.T) {
	s := &store.Store{Dir: t.TempDir()}
	h := Handler(s)
	get := func(path string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s: %d, want %d: %s", path, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	if !strings.Contains(get("/", 200), "Nothing has run yet") {
		t.Error("no message for an empty history")
	}
	now := time.Now()
	r := &store.Run{Pipeline: "shop", Status: store.Running, Started: now, Jobs: []*store.Job{
		{ID: "build", Status: store.Passed, Log: "001.log", Started: now, Finished: now.Add(time.Second)},
		{ID: "lint", Status: store.Failed, Reason: "step failed", Log: "002.log"},
		{ID: "test", Needs: []string{"build"}, Status: store.Waiting, Log: "003.log"},
		{ID: "ship", Needs: []string{"lint", "test"}, Status: store.Waiting, Log: "004.log"},
	}}
	if err := s.Create(r); err != nil {
		t.Fatal(err)
	}
	p, _ := s.LogPath(1, "001.log")
	_ = os.WriteFile(p, []byte("\x1b[32mgreen\x1b[0m <script>alert(1)</script>\n"), 0o644)
	if b := get("/", 200); !strings.Contains(b, "1 of 4") || !strings.Contains(b, `http-equiv="refresh"`) {
		t.Error(b)
	}
	if b := get("/runs/1", 200); strings.Count(b, `class="stage"`) != 3 {
		t.Error("want three columns:", b)
	}
	if b := get("/runs/1/001.log", 200); !strings.Contains(b, "green &lt;script&gt;") || strings.Contains(b, "\x1b") {
		t.Error("log not cleaned:", b)
	}
	if b := get("/runs/1/003.log", 200); !strings.Contains(b, "Nothing written yet") {
		t.Error(b)
	}
	for _, path := range []string{"/runs/2", "/runs/x", "/runs/1/009.log", "/runs/1/run.json", "/runs/1/..%2frun.json"} {
		get(path, 404)
	}
}
