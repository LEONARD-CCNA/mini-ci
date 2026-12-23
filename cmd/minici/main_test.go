//go:build unix

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "minici.yml"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	do := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), args, dir, &out, io.Discard)
		return out.String(), err
	}
	if _, err := do("run"); err == nil {
		t.Error("ran without a file")
	}
	write("name: demo\njobs: {b: {needs: [a], steps: [echo second]}, a: {steps: [echo first]}}")
	if out, err := do("plan"); err != nil || out != "a\nb  after a\n" {
		t.Error(out, err)
	}
	if out, err := do("run"); err != nil || !strings.Contains(out, "run 1 passed") {
		t.Error(out, err)
	}
	if out, err := do("log", "1", "b"); err != nil || !strings.Contains(out, "\nsecond\n") {
		t.Error(out, err)
	}
	write("jobs: {a: {steps: ['echo the reason; false']}}")
	if out, err := do("run"); err == nil || !strings.Contains(out, "the reason") {
		t.Error("a failure should end with an error and the last lines:", out, err)
	}
	for _, args := range [][]string{{}, {"dance"}, {"log"}, {"log", "x", "a"}, {"log", "9", "a"}, {"log", "1", "zzz"}, {"run", "-job", "zzz"}} {
		if _, err := do(args...); err == nil {
			t.Errorf("%q should fail", args)
		}
	}
}
