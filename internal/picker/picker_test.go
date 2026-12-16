package picker

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/IceLizzard/ballotarr/internal/jellyfin"
	"github.com/IceLizzard/ballotarr/internal/seerr"
)

var monday = time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC)

// fake is a small made-up TMDB.
type fake struct {
	films map[int]*seerr.Details
	recs  map[int][]int
	parts map[int][]int
}

func (f fake) Movie(_ context.Context, id int) (*seerr.Details, error) {
	if d := f.films[id]; d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("no film %d", id)
}
func (f fake) Recommendations(_ context.Context, id int) ([]seerr.Film, error) {
	var out []seerr.Film
	for _, r := range f.recs[id] {
		out = append(out, f.films[r].Film)
	}
	return out, nil
}
func (f fake) Discover(context.Context, map[string]string) ([]seerr.Film, error) {
	var out []seerr.Film
	for id := 500; id < 540; id++ {
		out = append(out, f.films[id].Film)
	}
	return out, nil
}
func (f fake) FindByTitle(context.Context, string, time.Time) (*seerr.Film, error) { return nil, nil }
func (f fake) EarlierParts(_ context.Context, c int, _ string) ([]int, error)      { return f.parts[c], nil }

func (f fake) add(id int, rating float64, lang string, genres ...int) *seerr.Details {
	d := &seerr.Details{Film: seerr.Film{ID: id, Title: fmt.Sprint("Film ", id), Rating: rating, Votes: 2000,
		Language: lang, Released: "2015-01-01", GenreIDs: genres}}
	f.films[id] = d
	return d
}

// world: films 1-3 are watched adventures, 100s recommended, 200s owned and
// unplayed, 500s come from discovery.
func world() (fake, *jellyfin.Snapshot) {
	f := fake{map[int]*seerr.Details{}, map[int][]int{}, map[int][]int{}}
	snap := &jellyfin.Snapshot{}
	own := func(id int, played bool) {
		item := fmt.Sprint("item", id)
		snap.Films = append(snap.Films, jellyfin.Film{ID: item, Name: fmt.Sprint("Film ", id), ProviderIDs: map[string]string{"Tmdb": fmt.Sprint(id)}})
		if played {
			snap.UserData = append(snap.UserData, jellyfin.UserData{UserID: "u", ItemID: item, Played: true, LastPlayedDate: monday.AddDate(0, 0, -id)})
		}
	}
	for id := 1; id <= 3; id++ {
		f.add(id, 8, "en", 12, 10751)
		own(id, true)
		for r := 100; r < 120; r++ {
			f.recs[id] = append(f.recs[id], r)
		}
	}
	for id := 100; id < 120; id++ {
		f.add(id, 7.5, "en", 12, 14)
	}
	for id := 200; id < 210; id++ {
		f.add(id, 7.5, "en", 10751)
		own(id, false)
	}
	for id := 500; id < 540; id++ {
		if id%2 == 0 {
			f.add(id, 8, "ko", 12)
		} else {
			f.add(id, 8, "en", 80, 53)
		}
	}
	return f, snap
}

func mustWeek(t *testing.T, f fake, snap *jellyfin.Snapshot, week time.Time, rested map[int]bool) []Pick {
	t.Helper()
	p, err := New(context.Background(), f, snap, 6.5, monday)
	if err != nil {
		t.Fatal(err)
	}
	picks, err := p.Week(context.Background(), week, rested)
	if err != nil {
		t.Fatal(err)
	}
	return picks
}

func TestWeekFillsEverySlotOnce(t *testing.T) {
	f, snap := world()
	picks := mustWeek(t, f, snap, monday, nil)
	if len(picks) != 5 {
		t.Fatalf("got %d picks, want 5: %+v", len(picks), picks)
	}
	seen := map[int]bool{}
	for _, k := range picks {
		id := k.Film.ID
		if seen[id] || id <= 3 {
			t.Errorf("film %d is a repeat or already watched", id)
		}
		seen[id] = true
		if (k.Slot == Shelf) != k.Owned || k.Owned != (id >= 200 && id < 300) {
			t.Errorf("%s picked film %d, owned=%v", k.Slot, id, k.Owned)
		}
		if k.Slot == SideStep && f.films[id].Language != "ko" {
			t.Errorf("side step picked %d, which isn't unusual", id)
		}
		if k.Slot == Wildcard && id%2 == 0 {
			t.Errorf("wildcard picked %d, which shares a favourite genre", id)
		}
	}
}

func TestWeekIsRepeatable(t *testing.T) {
	f, snap := world()
	a, b := mustWeek(t, f, snap, monday, nil), mustWeek(t, f, snap, monday, nil)
	for i := range a {
		if a[i].Film.ID != b[i].Film.ID {
			t.Errorf("slot %s changed from %d to %d", a[i].Slot, a[i].Film.ID, b[i].Film.ID)
		}
	}
}

func TestWeekNeverOffersUnsuitableFilms(t *testing.T) {
	f, snap := world()
	f.films[100].Rating = 6.4
	f.films[101].Votes = 20
	f.films[102].Released = "2026-12-01" // cinemas only
	f.films[103].MediaInfo = &struct {
		Status int `json:"status"`
	}{3} // already requested
	sequel := f.films[104]
	sequel.Collection = &seerr.Named{ID: 9, Name: "Saga"}
	f.parts[9] = []int{999} // an earlier part nobody has watched
	rested := map[int]bool{105: true}
	for i := range 40 {
		for _, k := range mustWeek(t, f, snap, monday.AddDate(0, 0, 7*i), rested) {
			if id := k.Film.ID; id >= 100 && id <= 105 {
				t.Fatalf("week %d offered film %d", i, id)
			}
		}
	}
}

func TestDroppedFilmsStayEligible(t *testing.T) {
	f, snap := world()
	// Only film 200 is left on the shelf, and someone gave up on it.
	snap.Films = append(snap.Films[:3:3], snap.Films[3])
	for i, kind := range []string{"VideoPlayback", "VideoPlaybackStopped"} {
		verb := []string{"is playing", "has finished playing"}[i]
		snap.Log = append(snap.Log, jellyfin.LogEntry{Name: "x " + verb + " Film 200 on TV", Type: kind,
			ItemID: "item200", UserID: "u", Date: monday.AddDate(0, 0, -5).Add(time.Duration(i) * 20 * time.Minute)})
	}
	for _, k := range mustWeek(t, f, snap, monday, nil) {
		if k.Slot == Shelf && k.Film.ID == 200 && strings.Contains(k.Reason, "never finished") {
			return
		}
	}
	t.Error("the dropped film should be offered, with a note")
}

func TestNewNeedsHistory(t *testing.T) {
	f, snap := world()
	snap.UserData = nil
	if _, err := New(context.Background(), f, snap, 6.5, monday); err == nil {
		t.Error("want an error when nothing has been watched")
	}
}
