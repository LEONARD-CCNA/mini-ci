package store

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func TestSaveAndList(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	if l, err := s.List(5); err != nil || len(l) != 0 {
		t.Fatal(l, err)
	}
	for range 12 { // past 9, so that sorting by name would go wrong
		if err := s.Create(&Run{Pipeline: "p", Status: Running, Started: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := s.List(3)
	if err != nil || len(l) != 3 || l[0].ID != 12 || l[2].ID != 10 {
		t.Fatal(l, err)
	}
	l[0].Status = Passed
	if err := s.Save(l[0]); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.Get(12); r.Status != Passed {
		t.Fatal(r.Status)
	}
	if _, err := s.Get(99); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestRunsStartedTogetherGetTheirOwnNumbers(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := s.Create(&Run{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if l, _ := s.List(100); len(l) != 20 {
		t.Fatalf("%d runs kept", len(l))
	}
}

func TestLogPathStaysInside(t *testing.T) {
	s := &Store{Dir: "x"}
	for _, n := range []string{"../run.json", "001.log/../../x", "a.log", ""} {
		if _, err := s.LogPath(1, n); err == nil {
			t.Errorf("accepted %q", n)
		}
	}
}
