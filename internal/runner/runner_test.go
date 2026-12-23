//go:build unix

package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LEONARD-CCNA/mini-ci/internal/pipeline"
	"github.com/LEONARD-CCNA/mini-ci/internal/store"
)

type result struct {
	*store.Run
	t   *testing.T
	dir string
	s   *store.Store
}

func run(t *testing.T, ctx context.Context, src, yaml string) result {
	t.Helper()
	p, err := pipeline.Parse([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	jobs, err := p.Plan("")
	if err != nil {
		t.Fatal(err)
	}
	s := &store.Store{Dir: filepath.Join(src, ".minici")}
	r, err := (&Runner{Source: src, Store: s, Parallel: 4, Secrets: p.Secrets}).Run(ctx, "t", jobs)
	if err != nil {
		t.Fatal(err)
	}
	return result{r, t, src, s}
}

func (r result) job(id string) *store.Job {
	for _, j := range r.Jobs {
		if j.ID == id {
			return j
		}
	}
	r.t.Fatalf("no job %s", id)
	return nil
}

func (r result) log(id string) string {
	p, err := r.s.LogPath(r.ID, r.job(id).Log)
	if err != nil {
		r.t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r result) want(status store.Status, jobs map[string]store.Status) {
	r.t.Helper()
	if r.Status != status {
		r.t.Errorf("run %s, want %s", r.Status, status)
	}
	for id, s := range jobs {
		if j := r.job(id); j.Status != s {
			r.t.Errorf("%s: %s (%s), want %s\n%s", id, j.Status, j.Reason, s, r.log(id))
		}
	}
}

func TestArtifactsFlowAndSourceIsUntouched(t *testing.T) {
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "in.txt"), []byte("sukari\n"), 0o644)
	r := run(t, t.Context(), src, `
jobs:
  build: {steps: ["mkdir out && tr a-z A-Z < in.txt > out/a.txt", "rm in.txt"], artifacts: [out]}
  middle: {needs: [build], steps: ["cat in.txt out/a.txt"]}
  last: {needs: [middle], steps: ["cat out/a.txt"]}
`)
	r.want(store.Passed, map[string]store.Status{"build": store.Passed, "middle": store.Passed, "last": store.Passed})
	if !strings.Contains(r.log("middle"), "sukari\nSUKARI\n") || !strings.Contains(r.log("last"), "SUKARI") {
		t.Error(r.log("middle"), r.log("last"))
	}
	if _, err := os.Stat(filepath.Join(src, "in.txt")); err != nil {
		t.Error("the job changed the real project")
	}
	if _, err := os.Stat(filepath.Join(r.s.RunDir(1), "work")); err == nil {
		t.Error("working copies were left behind")
	}
}

func TestFailureSkipsWhatDependsOnIt(t *testing.T) {
	r := run(t, t.Context(), t.TempDir(), `
jobs:
  bad: {steps: [echo before, exit 3, echo after]}
  child: {needs: [bad], steps: [echo x]}
  grandchild: {needs: [child], steps: [echo x]}
  shaky: {allow_failure: true, steps: ["false"]}
  fine: {needs: [shaky], steps: [echo x]}
`)
	r.want(store.Failed, map[string]store.Status{"bad": store.Failed, "fine": store.Passed, "shaky": store.Failed})
	if r.job("child").Status != store.Skipped || r.job("grandchild").Status != store.Skipped || r.job("child").Reason != "bad failed" {
		t.Errorf("%+v %+v", r.job("child"), r.job("grandchild"))
	}
	if l := r.log("bad"); !strings.Contains(l, "before") || strings.Contains(l, "after") {
		t.Error(l)
	}
}

func TestJobsRunSideBySide(t *testing.T) {
	started := time.Now()
	r := run(t, t.Context(), t.TempDir(), `jobs: {s: {matrix: {N: ["1","2","3","4"]}, steps: ["sleep 0.5; echo n=$N"]}}`)
	r.want(store.Passed, nil)
	if d := time.Since(started); d > 1500*time.Millisecond {
		t.Errorf("four half-second jobs took %s", d)
	}
	if !strings.Contains(r.log("s (N=3)"), "n=3") {
		t.Error(r.log("s (N=3)"))
	}
}

func TestTimeoutKillsEverythingTheStepStarted(t *testing.T) {
	src := t.TempDir()
	mark := filepath.Join(src, "still-alive")
	started := time.Now()
	r := run(t, t.Context(), src, `jobs: {slow: {timeout: 300ms, steps: ["(sleep 1; touch `+mark+`) & sleep 30"]}}`)
	r.want(store.Failed, map[string]store.Status{"slow": store.Failed})
	if time.Since(started) > 3*time.Second || !strings.Contains(r.job("slow").Reason, "longer than 300ms") {
		t.Error(time.Since(started), r.job("slow").Reason)
	}
	time.Sleep(time.Second)
	if _, err := os.Stat(mark); err == nil {
		t.Error("a background process outlived the job")
	}
}

func TestRetries(t *testing.T) {
	src := t.TempDir()
	count := filepath.Join(t.TempDir(), "n")
	r := run(t, t.Context(), src, `jobs: {flaky: {retries: 2, steps: ["echo x >> `+count+`; test $(wc -l < `+count+`) -ge 2"]}}`)
	r.want(store.Passed, map[string]store.Status{"flaky": store.Passed})
	if r.job("flaky").Attempts != 2 || !strings.Contains(r.log("flaky"), "attempt 2 of 3") {
		t.Error(r.job("flaky").Attempts, r.log("flaky"))
	}
}

func TestSecretsAreHidden(t *testing.T) {
	t.Setenv("TOKEN", "s3cr3t-value")
	r := run(t, t.Context(), t.TempDir(), `
secrets: [TOKEN]
jobs: {a: {steps: ['echo "token=$TOKEN"', 'printf s3cr3t; sleep 0.05; printf -- "-value\n"', 'printf "%s" "$TOKEN"', 'echo ${#TOKEN}']}}`)
	r.want(store.Passed, nil)
	if l := r.log("a"); strings.Contains(l, "s3cr3t-value") || strings.Count(l, "***") != 3 || !strings.Contains(l, "\n12\n") {
		t.Error(l)
	}
}

func TestMissingArtifactFailsTheJob(t *testing.T) {
	r := run(t, t.Context(), t.TempDir(), `jobs: {a: {steps: [echo hi], artifacts: [dist]}}`)
	r.want(store.Failed, map[string]store.Status{"a": store.Failed})
}

func TestCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(200*time.Millisecond, cancel)
	r := run(t, ctx, t.TempDir(), `jobs: {a: {steps: [sleep 30]}, b: {needs: [a], steps: [echo x]}}`)
	if r.Status != store.Canceled || r.job("a").Status != store.Canceled || r.job("b").Status != store.Skipped {
		t.Error(r.Status, r.job("a"), r.job("b"))
	}
}
