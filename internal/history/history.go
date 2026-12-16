// Package history works out what the household has actually watched.
//
// Jellyfin's watched tick misses a lot, so this also pairs start and stop
// events in the activity log to see how long each film was on.
package history

import (
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/IceLizzard/ballotarr/internal/jellyfin"
)

const (
	watchedMinutes = 45            // this long counts as watched...
	watchedShare   = 0.6           // ...or this share of a short film
	startedMinutes = 10            // less than this is someone pressing play by mistake
	longestSession = 5 * time.Hour // a longer gap means the stop event went missing
)

// Play is one film's history, merged across accounts.
type Play struct {
	TMDB    int // 0 if the film is no longer in the library
	Title   string
	Last    time.Time
	Minutes float64
	Ticked  bool // Jellyfin marked it watched
	Watched bool
}

// Started means it was put on and then dropped.
func (p Play) Started() bool { return !p.Watched && p.Minutes >= startedMinutes }

var logName = regexp.MustCompile(`^.+? (?:is playing|has finished playing) (.+) on .+$`)

func norm(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == ':' || r == '_' || r == '\'' || r == '.' {
			return -1
		}
		return r
	}, strings.ToLower(s))
}

// Derive returns one Play per film anyone has played, newest first.
func Derive(s *jellyfin.Snapshot) []Play {
	byID, byName := map[string]*jellyfin.Film{}, map[string]*jellyfin.Film{}
	for i := range s.Films {
		f := &s.Films[i]
		byID[norm(f.ID)], byName[norm(f.Name)] = f, f
	}
	plays := map[string]*Play{}
	runtime := map[string]float64{}
	at := func(f *jellyfin.Film, title string, when time.Time) *Play {
		key := norm(title)
		if f != nil {
			key = norm(f.ID)
		}
		p := plays[key]
		if p == nil {
			p = &Play{Title: title}
			if f != nil {
				p.TMDB, p.Title, runtime[key] = f.TMDB(), f.Name, f.Minutes()
			}
			plays[key] = p
		}
		if when.After(p.Last) {
			p.Last = when
		}
		return p
	}

	for _, d := range s.UserData {
		if f := byID[norm(d.ItemID)]; f != nil {
			p := at(f, f.Name, d.LastPlayedDate)
			p.Ticked = p.Ticked || d.Played
		}
	}

	log := append([]jellyfin.LogEntry(nil), s.Log...)
	sort.SliceStable(log, func(i, j int) bool { return log[i].Date.Before(log[j].Date) })
	started := map[string]time.Time{}
	for _, e := range log {
		m := logName.FindStringSubmatch(e.Name)
		if m == nil {
			continue
		}
		f := byID[norm(e.ItemID)]
		if f == nil {
			// Replacing a file gives the film a new ID, so try its name.
			f = byName[norm(m[1])]
		}
		if f == nil && strings.Contains(m[1], " - ") {
			continue // "Series - Episode"
		}
		session := e.UserID + "|" + e.ItemID
		if e.Type == "VideoPlayback" {
			started[session] = e.Date
			at(f, m[1], e.Date)
			continue
		}
		if t, ok := started[session]; ok {
			delete(started, session)
			if d := e.Date.Sub(t); d > 0 && d < longestSession {
				at(f, m[1], t).Minutes += d.Minutes()
			}
		}
	}

	out := make([]Play, 0, len(plays))
	for k, p := range plays {
		r := runtime[k]
		p.Watched = p.Ticked || p.Minutes >= watchedMinutes || (r > 0 && p.Minutes >= r*watchedShare)
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Last.Equal(out[j].Last) {
			return out[i].Last.After(out[j].Last)
		}
		return out[i].Title < out[j].Title
	})
	return out
}
