// Package pipeline reads a pipeline file and works out what has to run, and in
// what order.
package pipeline

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Pipeline is a file as written.
type Pipeline struct {
	Name    string            `yaml:"name"`
	Env     map[string]string `yaml:"env"`
	Secrets []string          `yaml:"secrets"` // environment variables to pass in and hide in logs
	Jobs    map[string]*Spec  `yaml:"jobs"`
}

// Spec is one job as written.
type Spec struct {
	Needs        []string            `yaml:"needs"`
	Env          map[string]string   `yaml:"env"`
	Matrix       map[string][]string `yaml:"matrix"`
	Steps        []Step              `yaml:"steps"`
	Timeout      time.Duration       `yaml:"timeout"`
	Retries      int                 `yaml:"retries"`
	AllowFailure bool                `yaml:"allow_failure"`
	Artifacts    []string            `yaml:"artifacts"`
}

// Step is one shell command. In YAML it's a string, or a mapping with name and run.
type Step struct {
	Name string `yaml:"name"`
	Run  string `yaml:"run"`
}

// UnmarshalYAML accepts both forms.
func (s *Step) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		s.Run = n.Value
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: a step is a command, or a mapping with name and run", n.Line)
	}
	for i := 0; i < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch k.Value {
		case "name":
			s.Name = v.Value
		case "run":
			s.Run = v.Value
		default:
			return fmt.Errorf("line %d: a step has no field %q", k.Line, k.Value)
		}
	}
	return nil
}

// Title is the step's name, or the first line of its command.
func (s Step) Title() string {
	if s.Name != "" {
		return s.Name
	}
	line, _, more := strings.Cut(strings.TrimSpace(s.Run), "\n")
	if more {
		line += " …"
	}
	return line
}

// Job is something to run: a spec, or one combination of a spec's matrix.
type Job struct {
	ID    string // "test" or "test (go=1.25, os=linux)"
	Spec  *Spec
	Env   map[string]string // from the pipeline, the job and the matrix, in rising priority
	Needs []*Job
}

// DefaultTimeout applies to a job that doesn't set its own.
const DefaultTimeout = 30 * time.Minute

const maxJobs = 200

var (
	jobName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Parse reads and checks a pipeline, reporting every mistake at once.
func Parse(b []byte) (*Pipeline, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	p := &Pipeline{}
	if err := dec.Decode(p); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("the file is empty")
		}
		return nil, err
	}
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if len(p.Jobs) == 0 {
		bad("no jobs")
	}
	checkEnv := func(where string, env map[string]string) {
		for _, k := range slices.Sorted(maps.Keys(env)) {
			if !envName.MatchString(k) {
				bad("%s: %q can't be an environment variable name", where, k)
			}
		}
	}
	checkEnv("pipeline", p.Env)
	for _, s := range p.Secrets {
		if !envName.MatchString(s) {
			bad("secrets: %q can't be an environment variable name", s)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Jobs)) {
		j := p.Jobs[name]
		if !jobName.MatchString(name) {
			bad("job %q: use letters, digits, dots, dashes and underscores in names", name)
		}
		if j == nil || len(j.Steps) == 0 {
			bad("job %s: no steps", name)
			continue
		}
		for i, s := range j.Steps {
			if strings.TrimSpace(s.Run) == "" {
				bad("job %s: step %d has nothing to run", name, i+1)
			}
		}
		checkEnv("job "+name, j.Env)
		for i, n := range j.Needs {
			if p.Jobs[n] == nil {
				bad("job %s: needs %q, which doesn't exist", name, n)
			}
			if slices.Contains(j.Needs[:i], n) {
				bad("job %s: needs %q twice", name, n)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(j.Matrix)) {
			if !envName.MatchString(k) || len(j.Matrix[k]) == 0 {
				bad("job %s: matrix %q needs a variable name and at least one value", name, k)
			}
		}
		if j.Timeout < 0 {
			bad("job %s: timeout is negative", name)
		}
		if j.Timeout == 0 {
			j.Timeout = DefaultTimeout
		}
		if j.Retries < 0 || j.Retries > 5 {
			bad("job %s: retries must be from 0 to 5", name)
		}
		for _, a := range j.Artifacts {
			if c := path.Clean(a); path.IsAbs(a) || c == "." || c == ".." || strings.HasPrefix(c, "../") {
				bad("job %s: artifact %q must be a path inside the project", name, a)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if loop := findLoop(p); loop != nil {
		return nil, fmt.Errorf("jobs wait for each other: %s", strings.Join(loop, " → "))
	}
	return p, nil
}

// findLoop returns a chain of jobs that leads back to its start, if there is one.
func findLoop(p *Pipeline) []string {
	const visiting, done = 1, 2
	state := map[string]int{}
	var trail []string
	var visit func(string) []string
	visit = func(n string) []string {
		state[n] = visiting
		trail = append(trail, n)
		for _, m := range p.Jobs[n].Needs {
			switch state[m] {
			case visiting:
				return append(slices.Clone(trail[slices.Index(trail, m):]), m)
			case 0:
				if l := visit(m); l != nil {
					return l
				}
			}
		}
		state[n] = done
		trail = trail[:len(trail)-1]
		return nil
	}
	for _, n := range slices.Sorted(maps.Keys(p.Jobs)) {
		if state[n] == 0 {
			if l := visit(n); l != nil {
				return l
			}
		}
	}
	return nil
}

// Plan lists the jobs to run, each after everything it needs. If only is not
// empty, just that job and what it needs are included.
func (p *Pipeline) Plan(only string) ([]*Job, error) {
	if only != "" && p.Jobs[only] == nil {
		return nil, fmt.Errorf("there is no job called %q", only)
	}
	built := map[string][]*Job{}
	var out []*Job
	var add func(string) error
	add = func(name string) error {
		if built[name] != nil {
			return nil
		}
		spec := p.Jobs[name]
		var needs []*Job
		for _, n := range spec.Needs {
			if err := add(n); err != nil {
				return err
			}
			needs = append(needs, built[n]...)
		}
		combos := combinations(spec.Matrix)
		if len(out)+len(combos) > maxJobs {
			return fmt.Errorf("the pipeline comes to more than %d jobs", maxJobs)
		}
		for _, c := range combos {
			j := &Job{ID: name, Spec: spec, Needs: needs, Env: map[string]string{}}
			maps.Copy(j.Env, p.Env)
			maps.Copy(j.Env, spec.Env)
			maps.Copy(j.Env, c)
			if len(c) > 0 {
				var parts []string
				for _, k := range slices.Sorted(maps.Keys(c)) {
					parts = append(parts, k+"="+c[k])
				}
				j.ID += " (" + strings.Join(parts, ", ") + ")"
			}
			built[name] = append(built[name], j)
			out = append(out, j)
		}
		return nil
	}
	names := slices.Sorted(maps.Keys(p.Jobs))
	if only != "" {
		names = []string{only}
	}
	for _, n := range names {
		if err := add(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func combinations(m map[string][]string) []map[string]string {
	out := []map[string]string{{}}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if len(out)*len(m[k]) > maxJobs+1 { // enough to be refused, without building them all
			return make([]map[string]string, maxJobs+1)
		}
		var next []map[string]string
		for _, c := range out {
			for _, v := range m[k] {
				d := maps.Clone(c)
				d[k] = v
				next = append(next, d)
			}
		}
		out = next
	}
	return out
}
