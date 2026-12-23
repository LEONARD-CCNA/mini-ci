// Package web shows the history of runs in a browser. It only reads.
package web

import (
	"embed"
	"errors"
	"html/template"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/LEONARD-CCNA/mini-ci/internal/store"
)

//go:embed page.html
var files embed.FS

var pages = template.Must(template.New("page.html").Funcs(template.FuncMap{
	"when": func(t time.Time) string { return t.Local().Format("2 Jan 2006, 15:04") },
	"done": func(r *store.Run) int {
		n := 0
		for _, j := range r.Jobs {
			if j.Status == store.Passed {
				n++
			}
		}
		return n
	},
	"stages": stages,
}).ParseFS(files, "page.html"))

type view struct {
	Title string
	Runs  []*store.Run
	Run   *store.Run
	Job   *store.Job
	Log   string
	Live  bool // reload the page every couple of seconds
}

// stages groups jobs into columns: each job goes one past the last thing it needs.
func stages(r *store.Run) [][]*store.Job {
	level := map[string]int{}
	var out [][]*store.Job
	for _, j := range r.Jobs { // jobs are saved after everything they need
		l := 0
		for _, n := range j.Needs {
			l = max(l, level[n]+1)
		}
		level[j.ID] = l
		if l == len(out) {
			out = append(out, nil)
		}
		out[l] = append(out[l], j)
	}
	return out
}

const maxLog = 1 << 20

var ansi = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

// Handler serves the pages.
func Handler(s *store.Store) http.Handler {
	show := func(w http.ResponseWriter, v view, err error) {
		switch {
		case errors.Is(err, store.ErrNotFound):
			http.Error(w, "not found", http.StatusNotFound)
			return
		case err != nil:
			http.Error(w, "could not read the runs", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = pages.Execute(w, v)
	}
	run := func(r *http.Request) (*store.Run, error) {
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			return nil, store.ErrNotFound
		}
		return s.Get(id)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		runs, err := s.List(50)
		v := view{Title: "Runs", Runs: runs}
		for _, r := range runs {
			v.Live = v.Live || r.Status == store.Running
		}
		show(w, v, err)
	})
	mux.HandleFunc("GET /runs/{id}", func(w http.ResponseWriter, r *http.Request) {
		x, err := run(r)
		if err != nil {
			show(w, view{}, err)
			return
		}
		show(w, view{Title: "Run " + strconv.Itoa(x.ID), Run: x, Live: x.Status == store.Running}, nil)
	})
	mux.HandleFunc("GET /runs/{id}/{log}", func(w http.ResponseWriter, r *http.Request) {
		x, err := run(r)
		if err != nil {
			show(w, view{}, err)
			return
		}
		for _, j := range x.Jobs {
			if j.Log != r.PathValue("log") {
				continue
			}
			text, err := readLog(s, x.ID, j.Log)
			show(w, view{Title: j.ID, Run: x, Job: j, Log: text, Live: j.Status == store.Running}, err)
			return
		}
		show(w, view{}, store.ErrNotFound)
	})
	return mux
}

// readLog returns the last part of a log, which is where the trouble usually is.
func readLog(s *store.Store, id int, name string) (string, error) {
	p, err := s.LogPath(id, name)
	if err != nil {
		return "", err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil // the job hasn't started
	} else if err != nil {
		return "", err
	}
	defer f.Close()
	head := ""
	if info, err := f.Stat(); err == nil && info.Size() > maxLog {
		if _, err := f.Seek(-maxLog, io.SeekEnd); err != nil {
			return "", err
		}
		head = "(showing the last megabyte)\n"
	}
	b, err := io.ReadAll(io.LimitReader(f, maxLog))
	return head + ansi.ReplaceAllString(string(b), ""), err
}
