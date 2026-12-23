package pipeline

import (
	"strings"
	"testing"
	"time"
)

func parse(t *testing.T, s string) *Pipeline {
	t.Helper()
	p, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ids(jobs []*Job) string {
	var out []string
	for _, j := range jobs {
		out = append(out, j.ID)
	}
	return strings.Join(out, "; ")
}

const good = `
name: shop
env: {MODE: ci, WHO: pipeline}
jobs:
  deploy: {needs: [test, lint], steps: [./deploy]}
  test:
    needs: [build]
    env: {WHO: job}
    matrix: {OS: [linux, mac], V: ["1", "2"]}
    timeout: 90s
    steps:
      - go test
      - {name: Report, run: "cat out\necho done"}
  lint: {steps: [lint]}
  build: {steps: [make]}
  docs: {steps: [docs]}
`

func TestPlanOrderAndMatrix(t *testing.T) {
	p := parse(t, good)
	jobs, err := p.Plan("")
	if err != nil {
		t.Fatal(err)
	}
	want := "build; test (OS=linux, V=1); test (OS=linux, V=2); test (OS=mac, V=1); test (OS=mac, V=2); lint; deploy; docs"
	if got := ids(jobs); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	j := jobs[2]
	if j.Env["MODE"] != "ci" || j.Env["WHO"] != "job" || j.Env["V"] != "2" || j.Spec.Timeout != 90*time.Second {
		t.Fatalf("%+v", j)
	}
	if ids(jobs[6].Needs) != "test (OS=linux, V=1); test (OS=linux, V=2); test (OS=mac, V=1); test (OS=mac, V=2); lint" {
		t.Fatal(ids(jobs[6].Needs))
	}
	if s := j.Spec.Steps; s[0].Title() != "go test" || s[1].Title() != "Report" {
		t.Fatal(s)
	}
}

func TestPlanOneJob(t *testing.T) {
	p := parse(t, good)
	if jobs, err := p.Plan("lint"); err != nil || ids(jobs) != "lint" {
		t.Fatal(ids(jobs), err)
	}
	if jobs, _ := p.Plan("test"); !strings.HasPrefix(ids(jobs), "build; test") {
		t.Fatal(ids(jobs))
	}
	if _, err := p.Plan("nope"); err == nil {
		t.Fatal("accepted an unknown job")
	}
}

func TestMistakesAreExplained(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", "empty"},
		{"jobs: {}", "no jobs"},
		{"jobs: {a: {steps: []}}", "no steps"},
		{"jobs: {a: {steps: ['  ']}}", "nothing to run"},
		{"jobs: {a: {step: [x]}}", "step"},
		{"jobs: {a: {steps: [{rum: x}]}}", `no field "rum"`},
		{"jobs: {a: {needs: [b], steps: [x]}}", "doesn't exist"},
		{"jobs: {a: {needs: [b], steps: [x]}, b: {needs: [c], steps: [x]}, c: {needs: [b], steps: [x]}}", "b → c → b"},
		{"jobs: {a: {needs: [a], steps: [x]}}", "a → a"},
		{"jobs: {a/b: {steps: [x]}}", "in names"},
		{"jobs: {a: {steps: [x], artifacts: [../x]}}", "inside the project"},
		{"jobs: {a: {steps: [x], artifacts: [/etc]}}", "inside the project"},
		{"jobs: {a: {steps: [x], env: {'A=B': c}}}", "variable name"},
		{"jobs: {a: {steps: [x], retries: 50}}", "retries"},
	} {
		if _, err := Parse([]byte(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want something about %q", c.in, err, c.want)
		}
	}
}

func TestHugeMatrixIsRefused(t *testing.T) {
	v := "[" + strings.Repeat("a,", 99) + "a]"
	p := parse(t, "jobs: {a: {steps: [x], matrix: {A: "+v+", B: "+v+", C: "+v+", D: "+v+"}}}")
	if _, err := p.Plan(""); err == nil {
		t.Fatal("accepted 100 million jobs")
	}
}
