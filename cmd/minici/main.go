//go:build unix

// Command minici runs a pipeline file on this computer and shows past runs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/LEONARD-CCNA/mini-ci/internal/pipeline"
	"github.com/LEONARD-CCNA/mini-ci/internal/runner"
	"github.com/LEONARD-CCNA/mini-ci/internal/store"
	"github.com/LEONARD-CCNA/mini-ci/internal/web"
)

const usage = `minici: run a project's pipeline.

  minici run   [-f minici.yml] [-job name] [-parallel 4] [-keep]   run it
  minici plan  [-f minici.yml] [-job name]                         show what would run
  minici log   <run> <job>                                         print a job's log
  minici serve [-listen 127.0.0.1:8090]                            show runs in a browser

Runs are kept in .minici in the project's folder; add it to .gitignore.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := run(ctx, os.Args[1:], ".", os.Stdout, os.Stderr)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(os.Stderr, "minici:", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, dir string, out, errOut io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return flag.ErrHelp
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, usage) }
	file := fs.String("f", "minici.yml", "pipeline file")
	only := fs.String("job", "", "run just this job and what it needs")
	parallel := fs.Int("parallel", runtime.NumCPU(), "jobs at once")
	keep := fs.Bool("keep", false, "keep working copies")
	listen := fs.String("listen", "127.0.0.1:8090", "address for the web view")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	s := &store.Store{Dir: filepath.Join(dir, ".minici")}
	switch args[0] {
	case "run", "plan":
		path := *file
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		p, err := pipeline.Parse(b)
		if err != nil {
			return fmt.Errorf("%s: %w", *file, err)
		}
		if p.Name == "" {
			abs, _ := filepath.Abs(dir)
			p.Name = filepath.Base(abs)
		}
		jobs, err := p.Plan(*only)
		if err != nil {
			return err
		}
		if args[0] == "plan" {
			for _, j := range jobs {
				fmt.Fprint(out, j.ID)
				if len(j.Spec.Needs) > 0 {
					fmt.Fprint(out, "  after ", strings.Join(j.Spec.Needs, ", "))
				}
				fmt.Fprintln(out)
			}
			return nil
		}
		r := &runner.Runner{Source: dir, Store: s, Parallel: *parallel, Secrets: p.Secrets, Out: out, Keep: *keep}
		res, err := r.Run(ctx, p.Name, jobs)
		if err != nil {
			return err
		}
		if res.Status != store.Passed {
			for _, j := range res.Jobs {
				if j.Status == store.Failed && !j.AllowFailure {
					fmt.Fprintf(out, "\nlast lines of %s:\n%s", j.ID, tail(s, res.ID, j.Log, 15))
				}
			}
			return fmt.Errorf("run %d %s", res.ID, res.Status)
		}
		return nil
	case "log":
		var id int
		if fs.NArg() != 2 {
			return errors.New("give a run number and a job")
		}
		if _, err := fmt.Sscan(fs.Arg(0), &id); err != nil {
			return fmt.Errorf("%q is not a run number", fs.Arg(0))
		}
		r, err := s.Get(id)
		if err != nil {
			return fmt.Errorf("run %d: %w", id, err)
		}
		for _, j := range r.Jobs {
			if j.ID == fs.Arg(1) {
				fmt.Fprint(out, tail(s, id, j.Log, 0))
				return nil
			}
		}
		return fmt.Errorf("run %d has no job %q", id, fs.Arg(1))
	case "serve":
		ln, err := net.Listen("tcp", *listen)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "runs are at http://%s\n", ln.Addr())
		srv := &http.Server{Handler: web.Handler(s), ReadHeaderTimeout: 5 * time.Second}
		defer context.AfterFunc(ctx, func() { srv.Close() })()
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
	fmt.Fprint(errOut, usage)
	return fmt.Errorf("unknown command %q", args[0])
}

// tail returns the last n lines of a log, or all of it if n is 0.
func tail(s *store.Store, id int, name string, n int) string {
	p, err := s.LogPath(id, name)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	lines := strings.SplitAfter(strings.TrimSuffix(string(b), "\n"), "\n")
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "") + "\n"
}
