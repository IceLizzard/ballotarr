package history

import (
	"testing"
	"time"

	"github.com/IceLizzard/ballotarr/internal/jellyfin"
)

var start = time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)

func film(id, name string) jellyfin.Film {
	return jellyfin.Film{ID: id, Name: name, RunTimeTicks: 120 * 600_000_000, ProviderIDs: map[string]string{"Tmdb": "7"}}
}

func session(user, item, title string, at time.Time, length time.Duration) []jellyfin.LogEntry {
	return []jellyfin.LogEntry{
		{Name: user + " is playing " + title + " on TV", Type: "VideoPlayback", ItemID: item, UserID: user, Date: at},
		{Name: user + " has finished playing " + title + " on TV", Type: "VideoPlaybackStopped", ItemID: item, UserID: user, Date: at.Add(length)},
	}
}

func TestDerive(t *testing.T) {
	a := film("AB-1", "Dune: Part Two")
	tests := []struct {
		name             string
		snap             jellyfin.Snapshot
		want             int
		watched, started bool
	}{
		{"long session counts as watched", jellyfin.Snapshot{Films: []jellyfin.Film{a}, Log: session("x", "ab1", a.Name, start, 50*time.Minute)}, 1, true, false},
		{"short session counts as dropped", jellyfin.Snapshot{Films: []jellyfin.Film{a}, Log: session("x", "ab1", a.Name, start, 20*time.Minute)}, 1, false, true},
		{"a mistaken play counts as neither", jellyfin.Snapshot{Films: []jellyfin.Film{a}, Log: session("x", "ab1", a.Name, start, time.Minute)}, 1, false, false},
		{"a missing stop event isn't a long watch", jellyfin.Snapshot{Films: []jellyfin.Film{a}, Log: session("x", "ab1", a.Name, start, 20*time.Hour)}, 1, false, false},
		{"replaced file still matches by name", jellyfin.Snapshot{Films: []jellyfin.Film{a}, Log: session("x", "old", a.Name, start, time.Hour)}, 1, true, false},
		{"tick from any account counts", jellyfin.Snapshot{Films: []jellyfin.Film{a}, UserData: []jellyfin.UserData{{UserID: "y", ItemID: "AB-1", Played: true}}}, 1, true, false},
		{"episodes are ignored", jellyfin.Snapshot{Log: session("x", "e1", "Outlander - Sassenach", start, time.Hour)}, 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Derive(&tt.snap)
			if len(got) != tt.want {
				t.Fatalf("got %d plays, want %d", len(got), tt.want)
			}
			if tt.want == 1 && (got[0].Watched != tt.watched || got[0].Started() != tt.started) {
				t.Errorf("watched=%v started=%v, want %v and %v", got[0].Watched, got[0].Started(), tt.watched, tt.started)
			}
		})
	}
}

func TestDeriveMergesAccountsAndKeepsDeletedFilms(t *testing.T) {
	a := film("1", "Cats")
	log := append(session("x", "1", "Cats", start, 25*time.Minute), session("y", "1", "Cats", start.Add(24*time.Hour), 25*time.Minute)...)
	log = append(log, session("x", "gone", "The Odyssey", start, time.Hour)...)
	got := Derive(&jellyfin.Snapshot{Films: []jellyfin.Film{a}, Log: log})
	if len(got) != 2 {
		t.Fatalf("got %d plays, want 2", len(got))
	}
	if got[0].Title != "Cats" || got[0].Minutes != 50 {
		t.Errorf("got %s with %.0f minutes, want Cats with 50", got[0].Title, got[0].Minutes)
	}
	if got[1].TMDB != 0 || !got[1].Watched {
		t.Errorf("the deleted film should be watched with no TMDB ID: %+v", got[1])
	}
}
