// Package store keeps the history of runs as plain files: one folder per run with
// its state in run.json and one log per job.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Status of a run, a job or a step.
type Status string

// All the states something can be in.
const (
	Waiting  Status = "waiting"
	Running  Status = "running"
	Passed   Status = "passed"
	Failed   Status = "failed"
	Skipped  Status = "skipped" // something it needs didn't pass
	Canceled Status = "canceled"
)

// Run is one go through a pipeline.
type Run struct {
	ID       int       `json:"id"`
	Pipeline string    `json:"pipeline"`
	Commit   string    `json:"commit,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Status   Status    `json:"status"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
	Jobs     []*Job    `json:"jobs"`
}

// Job is one job in a run.
type Job struct {
	ID           string    `json:"id"`
	Needs        []string  `json:"needs,omitempty"`
	Status       Status    `json:"status"`
	AllowFailure bool      `json:"allow_failure,omitempty"`
	Attempts     int       `json:"attempts,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	Started      time.Time `json:"started,omitzero"`
	Finished     time.Time `json:"finished,omitzero"`
	Log          string    `json:"log"`
}

func took(from, to time.Time) time.Duration {
	if from.IsZero() {
		return 0
	}
	if to.IsZero() {
		to = time.Now()
	}
	return to.Sub(from).Round(10 * time.Millisecond)
}

// Took is how long the run has been going, or took.
func (r *Run) Took() time.Duration { return took(r.Started, r.Finished) }

// Took is how long the job has been going, or took.
func (j *Job) Took() time.Duration { return took(j.Started, j.Finished) }

// Store is a folder of runs.
type Store struct {
	Dir string
	mu  sync.Mutex
}

// ErrNotFound means there's no such run or log.
var ErrNotFound = errors.New("not found")

// RunDir is the folder of one run.
func (s *Store) RunDir(id int) string { return filepath.Join(s.Dir, "runs", strconv.Itoa(id)) }

// Create gives the run the next number and makes its folder.
func (s *Store) Create(r *Run) error {
	if err := os.MkdirAll(filepath.Join(s.Dir, "runs"), 0o755); err != nil {
		return err
	}
	ids, err := s.ids()
	if err != nil {
		return err
	}
	r.ID = 1
	if len(ids) > 0 {
		r.ID = ids[0] + 1
	}
	// Mkdir fails if the folder exists, so two runs starting together can't share a number.
	for {
		err := os.Mkdir(s.RunDir(r.ID), 0o755)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		r.ID++
	}
	if err := os.Mkdir(filepath.Join(s.RunDir(r.ID), "logs"), 0o755); err != nil {
		return err
	}
	return s.Save(r)
}

// Save writes the run's state. It replaces the file in one move, so a reader never
// sees half of it.
func (s *Store) Save(r *Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	file := filepath.Join(s.RunDir(r.ID), "run.json")
	if err := os.WriteFile(file+".new", b, 0o644); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

func (s *Store) ids() ([]int, error) {
	entries, err := os.ReadDir(filepath.Join(s.Dir, "runs"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ids []int
	for _, e := range entries {
		if id, err := strconv.Atoi(e.Name()); err == nil && e.IsDir() {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	slices.Reverse(ids)
	return ids, nil
}

// List returns up to max runs, newest first.
func (s *Store) List(max int) ([]*Run, error) {
	ids, err := s.ids()
	if err != nil {
		return nil, err
	}
	var out []*Run
	for _, id := range ids {
		if len(out) == max {
			break
		}
		if r, err := s.Get(id); err == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// Get reads one run.
func (s *Store) Get(id int) (*Run, error) {
	b, err := os.ReadFile(filepath.Join(s.RunDir(id), "run.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	} else if err != nil {
		return nil, err
	}
	r := &Run{}
	if err := json.Unmarshal(b, r); err != nil {
		return nil, fmt.Errorf("run %d: %w", id, err)
	}
	return r, nil
}

var logName = regexp.MustCompile(`^[0-9]{3}\.log$`)

// LogPath is where a job's log is, for a name taken from Job.Log.
func (s *Store) LogPath(id int, name string) (string, error) {
	if !logName.MatchString(name) {
		return "", ErrNotFound
	}
	return filepath.Join(s.RunDir(id), "logs", name), nil
}
