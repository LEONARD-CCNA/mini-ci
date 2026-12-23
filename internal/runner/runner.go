//go:build unix

// Package runner carries out a plan: it starts each job as soon as everything it
// needs has passed, several at a time, each in its own copy of the project.
package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/LEONARD-CCNA/mini-ci/internal/pipeline"
	"github.com/LEONARD-CCNA/mini-ci/internal/store"
)

// Runner holds what stays the same between runs.
type Runner struct {
	Source   string // the project
	Store    *store.Store
	Parallel int
	Secrets  []string  // names of environment variables to pass in and hide
	Out      io.Writer // progress, if not nil
	Keep     bool      // leave the working copies in place afterwards
}

type runState struct {
	*Runner
	run    *store.Run
	mu     sync.Mutex // guards run and its jobs
	hide   *strings.Replacer
	secret []string // NAME=value
}

// Run carries out the jobs and records the result. The error is for trouble with
// the runner itself; a failing job shows in the returned run's status.
func (r *Runner) Run(ctx context.Context, name string, jobs []*pipeline.Job) (*store.Run, error) {
	run := &store.Run{Pipeline: name, Status: store.Running, Started: time.Now()}
	run.Commit, run.Branch = gitInfo(r.Source)
	for i, j := range jobs {
		sj := &store.Job{ID: j.ID, Status: store.Waiting, AllowFailure: j.Spec.AllowFailure, Log: fmt.Sprintf("%03d.log", i+1)}
		for _, n := range j.Needs {
			sj.Needs = append(sj.Needs, n.ID)
		}
		run.Jobs = append(run.Jobs, sj)
	}
	st := &runState{Runner: r, run: run}
	var pairs []string
	for _, s := range r.Secrets {
		v, ok := os.LookupEnv(s)
		if !ok || v == "" {
			return nil, fmt.Errorf("the pipeline needs the secret %s, which isn't set in the environment", s)
		}
		st.secret = append(st.secret, s+"="+v)
		for _, line := range strings.Split(v, "\n") { // output is filtered line by line
			if line = strings.TrimSpace(line); line != "" {
				pairs = append(pairs, line)
			}
		}
	}
	// Longest first, so that a secret containing another is hidden whole.
	slices.SortFunc(pairs, func(a, b string) int { return len(b) - len(a) })
	var repl []string
	for _, p := range pairs {
		repl = append(repl, p, "***")
	}
	st.hide = strings.NewReplacer(repl...)
	if err := r.Store.Create(run); err != nil {
		return nil, err
	}
	st.say("run %d: %s, %d jobs", run.ID, name, len(jobs))

	slots := make(chan struct{}, max(1, r.Parallel))
	finished := map[*pipeline.Job]chan struct{}{}
	for _, j := range jobs {
		finished[j] = make(chan struct{})
	}
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Go(func() {
			defer close(finished[j])
			for _, n := range j.Needs {
				<-finished[n]
			}
			if reason := st.blocked(jobs, j); reason != "" {
				st.update(run.Jobs[i], func(s *store.Job) { s.Status, s.Reason = store.Skipped, reason })
				return
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
			}
			if ctx.Err() != nil {
				st.update(run.Jobs[i], func(s *store.Job) { s.Status = store.Canceled })
				return
			}
			st.job(ctx, j, run.Jobs[i])
		})
	}
	wg.Wait()

	run.Status, run.Finished = store.Passed, time.Now()
	for _, j := range run.Jobs {
		if j.Status == store.Canceled {
			run.Status = store.Canceled
			break
		}
		if j.Status == store.Failed && !j.AllowFailure {
			run.Status = store.Failed
		}
	}
	if !r.Keep {
		_ = os.RemoveAll(filepath.Join(r.Store.RunDir(run.ID), "work"))
	}
	st.say("run %d %s in %s", run.ID, run.Status, run.Took())
	return run, r.Store.Save(run)
}

func (st *runState) say(format string, a ...any) {
	if st.Out != nil {
		st.mu.Lock()
		defer st.mu.Unlock()
		fmt.Fprintf(st.Out, format+"\n", a...)
	}
}

func (st *runState) update(j *store.Job, f func(*store.Job)) {
	st.mu.Lock()
	f(j)
	status, reason, d := j.Status, j.Reason, j.Took()
	_ = st.Store.Save(st.run)
	st.mu.Unlock()
	line := fmt.Sprintf("  %-9s %s", status, j.ID)
	if status == store.Passed || status == store.Failed {
		line += fmt.Sprintf("  %s", d)
	}
	if reason != "" {
		line += "  (" + reason + ")"
	}
	st.say("%s", line)
}

func (st *runState) blocked(jobs []*pipeline.Job, j *pipeline.Job) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, n := range j.Needs {
		s := st.run.Jobs[slices.Index(jobs, n)]
		if s.Status != store.Passed && !(s.Status == store.Failed && s.AllowFailure) {
			return n.ID + " " + string(s.Status)
		}
	}
	return ""
}

func (st *runState) job(ctx context.Context, j *pipeline.Job, s *store.Job) {
	st.update(s, func(s *store.Job) { s.Status, s.Started = store.Running, time.Now() })
	var err error
	for attempt := 1; attempt <= j.Spec.Retries+1; attempt++ {
		st.mu.Lock()
		s.Attempts = attempt
		st.mu.Unlock()
		if err = st.attempt(ctx, j, s, attempt); err == nil || ctx.Err() != nil {
			break
		}
	}
	st.update(s, func(s *store.Job) {
		s.Finished = time.Now()
		switch {
		case err == nil:
			s.Status = store.Passed
		case ctx.Err() != nil:
			s.Status = store.Canceled
		default:
			s.Status, s.Reason = store.Failed, err.Error()
		}
	})
}

func slug(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r) {
			return r
		}
		return '_'
	}, id)
}

func (st *runState) attempt(ctx context.Context, j *pipeline.Job, s *store.Job, n int) (err error) {
	path, err := st.Store.LogPath(st.run.ID, s.Log)
	if err != nil {
		return err
	}
	mode := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	file, err := os.OpenFile(path, mode, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()
	log := &lines{w: file, hide: st.hide}
	defer log.flush()
	if n > 1 {
		log.printf("--- attempt %d of %d", n, j.Spec.Retries+1)
	}

	ctx, cancel := context.WithTimeout(ctx, j.Spec.Timeout)
	defer cancel()
	base := filepath.Join(st.Store.RunDir(st.run.ID), "work")
	// The job's number keeps two matrix jobs whose names look alike once cleaned apart.
	dir := filepath.Join(base, strings.TrimSuffix(s.Log, ".log")+"-"+slug(j.ID))
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := copyTree(st.Source, dir, st.Store.Dir); err != nil {
		return fmt.Errorf("copying the project: %w", err)
	}
	for _, need := range allNeeds(j) {
		from := filepath.Join(st.Store.RunDir(st.run.ID), "artifacts", st.number(need))
		if _, err := os.Stat(from); err == nil {
			if err := copyTree(from, dir, ""); err != nil {
				return fmt.Errorf("fetching artifacts of %s: %w", need, err)
			}
		}
	}

	env := append(os.Environ(), "CI=true", "MINICI_RUN="+fmt.Sprint(st.run.ID), "MINICI_JOB="+j.ID, "MINICI_COMMIT="+st.run.Commit)
	for k, v := range j.Env {
		env = append(env, k+"="+v)
	}
	env = append(env, st.secret...)
	for i, step := range j.Spec.Steps {
		log.printf("$ %s", step.Title())
		started := time.Now()
		cmd := exec.CommandContext(ctx, "sh", "-ec", step.Run)
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, log, log
		// The step gets its own process group, so that stopping it also stops
		// anything it started.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = 2 * time.Second
		err := cmd.Run()
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // leftovers in the background
		}
		log.flush()
		if ctx.Err() == context.DeadlineExceeded {
			log.printf("stopped: the job went over its limit of %s", j.Spec.Timeout)
			return fmt.Errorf("took longer than %s", j.Spec.Timeout)
		}
		if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			log.printf("step %d failed: %v", i+1, err)
			return fmt.Errorf("step %q: %w", step.Title(), err)
		}
		log.printf("ok in %s", time.Since(started).Round(time.Millisecond))
	}
	return st.keep(j, s, dir)
}

// number is the folder name for a job's artifacts.
func (st *runState) number(id string) string {
	for _, s := range st.run.Jobs {
		if s.ID == id {
			return strings.TrimSuffix(s.Log, ".log")
		}
	}
	return ""
}

func (st *runState) keep(j *pipeline.Job, s *store.Job, dir string) error {
	for _, a := range j.Spec.Artifacts {
		from := filepath.Join(dir, filepath.FromSlash(a))
		if _, err := os.Lstat(from); err != nil {
			return fmt.Errorf("artifact %s was not made", a)
		}
		to := filepath.Join(st.Store.RunDir(st.run.ID), "artifacts", st.number(s.ID), filepath.FromSlash(a))
		if err := copyTree(from, to, ""); err != nil {
			return fmt.Errorf("keeping artifact %s: %w", a, err)
		}
	}
	return nil
}

// allNeeds lists everything a job depends on, directly or not, furthest first.
func allNeeds(j *pipeline.Job) []string {
	var out []string
	seen := map[*pipeline.Job]bool{}
	var walk func(*pipeline.Job)
	walk = func(j *pipeline.Job) {
		for _, n := range j.Needs {
			if !seen[n] {
				seen[n] = true
				walk(n)
				out = append(out, n.ID)
			}
		}
	}
	walk(j)
	return out
}

// copyTree copies a file or folder, leaving out .git and the runner's own folder.
func copyTree(from, to, skip string) error {
	skipAbs := ""
	if skip != "" {
		skipAbs, _ = filepath.Abs(skip)
	}
	return filepath.WalkDir(from, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if abs, _ := filepath.Abs(path); d.IsDir() && (abs == skipAbs || (d.Name() == ".git" && path != from)) {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(dst, 0o755)
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(dst)
			return os.Symlink(target, dst)
		case info.Mode().IsRegular():
			return copyFile(path, dst, info.Mode().Perm())
		}
		return nil // sockets, pipes and devices
	})
}

func copyFile(from, to string, mode os.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	_ = os.Remove(to) // replace a link instead of writing through it
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func gitInfo(dir string) (commit, branch string) {
	get := func(args ...string) string {
		b, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	return get("rev-parse", "--short", "HEAD"), get("branch", "--show-current")
}

// lines writes whole lines at a time, with secrets blanked out. Holding back a part
// line means a secret split between two writes is still caught.
type lines struct {
	mu   sync.Mutex
	w    io.Writer
	hide *strings.Replacer
	buf  []byte
}

const longLine = 64 << 10

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, b...)
	end := strings.LastIndexByte(string(l.buf), '\n') + 1
	if end == 0 && len(l.buf) > longLine {
		end = len(l.buf)
	}
	if end > 0 {
		if _, err := l.hide.WriteString(l.w, string(l.buf[:end])); err != nil {
			return 0, err
		}
		l.buf = append(l.buf[:0], l.buf[end:]...)
	}
	return len(b), nil
}

func (l *lines) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		_, _ = l.hide.WriteString(l.w, string(l.buf)+"\n")
		l.buf = l.buf[:0]
	}
}

func (l *lines) printf(format string, a ...any) {
	l.flush()
	_, _ = fmt.Fprintf(l, format+"\n", a...)
}
