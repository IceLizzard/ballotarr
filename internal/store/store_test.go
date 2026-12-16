package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Weeks = []*Week{{Friday: "2026-12-25", Phase: Open, Films: []Film{{TMDB: 1, Voters: []Voter{{"9", "A"}}}}}}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if w := got.Current(); w == nil || w.Friday != "2026-12-25" || w.Films[0].Voters[0].Name != "A" {
		t.Errorf("loaded %+v", w)
	}
	if files, _ := os.ReadDir(filepath.Dir(path)); len(files) != 1 {
		t.Errorf("temporary files left behind: %v", files)
	}
	os.WriteFile(path, []byte("{oops"), 0o600)
	if _, err := Load(path); err == nil {
		t.Error("a damaged file must not be treated as empty")
	}
}

func TestRested(t *testing.T) {
	closed := time.Date(2026, 1, 7, 20, 0, 0, 0, time.UTC)
	s := &Store{Weeks: []*Week{
		{Phase: Finished, Closes: closed, Winner: 1, Films: []Film{{TMDB: 1, Voters: []Voter{{"a", ""}}}, {TMDB: 2, Voters: []Voter{{"a", ""}}}, {TMDB: 3}}},
		{Phase: Missed, Closes: closed, Films: []Film{{TMDB: 4}}},
	}}
	for weeks, want := range map[int][]int{7: {1, 2, 3}, 9: {1, 3}, 17: {1}, 53: {}} {
		got := s.Rested(closed.AddDate(0, 0, 7*weeks))
		if len(got) != len(want) {
			t.Errorf("after %d weeks got %v, want %v", weeks, got, want)
		}
		for _, id := range want {
			if !got[id] {
				t.Errorf("after %d weeks film %d should still rest", weeks, id)
			}
		}
	}
}
