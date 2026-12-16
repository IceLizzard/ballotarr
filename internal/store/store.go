// Package store saves each week's progress in one JSON file.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Phase is how far a week has got.
type Phase string

const (
	Picked   Phase = "picked"  // films chosen, poll not confirmed
	Open     Phase = "open"    // people are voting
	Closed   Phase = "closed"  // votes counted, result not announced
	Waiting  Phase = "waiting" // getting the winner ready for Friday
	Finished Phase = "finished"
	Missed   Phase = "missed" // the service was down for the whole vote
)

type Voter struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Film struct {
	TMDB     int     `json:"tmdb"`
	Title    string  `json:"title"`
	Year     int     `json:"year"`
	Runtime  int     `json:"runtime"`
	Rating   float64 `json:"rating"`
	Poster   string  `json:"poster"`
	Overview string  `json:"overview"`
	Slot     string  `json:"slot"`
	Reason   string  `json:"reason"`
	Owned    bool    `json:"owned"`
	Answer   int     `json:"answer,omitempty"` // Discord's ID for this option
	Voters   []Voter `json:"voters,omitempty"`
}

type Week struct {
	Friday string    `json:"friday"` // such as 2026-12-25
	Phase  Phase     `json:"phase"`
	Closes time.Time `json:"closes"`
	Poll   string    `json:"poll,omitempty"` // Discord message ID
	Films  []Film    `json:"films"`
	Winner int       `json:"winner,omitempty"` // TMDB ID, 0 if nobody voted
	How    string    `json:"how,omitempty"`    // how a tie was settled
	Test   bool      `json:"test,omitempty"`

	Requested bool   `json:"requested,omitempty"` // Seerr has the winner
	Item      string `json:"item,omitempty"`      // the winner's Jellyfin ID, once it arrives
	Warned    bool   `json:"warned,omitempty"`    // said on Thursday that it's late
}

func (w *Week) Done() bool { return w.Phase == Finished || w.Phase == Missed }

type Store struct {
	path  string
	Weeks []*Week `json:"weeks"` // oldest first
}

// Load reads the file, or starts empty if there isn't one yet. With an empty
// path nothing is saved to disk.
func Load(path string) (*Store, error) {
	s := &Store{path: path}
	if path == "" {
		return s, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, s); err != nil {
		return nil, fmt.Errorf("%s is damaged, so move it aside or restore it: %w", path, err)
	}
	return s, nil
}

// Save replaces the file in one step, so a power cut can't leave half of it.
func (s *Store) Save() error {
	if s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".ballotarr-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}

// Won returns the winning film, or nil if nobody voted.
func (w *Week) Won() *Film {
	for i := range w.Films {
		if w.Winner != 0 && w.Films[i].TMDB == w.Winner {
			return &w.Films[i]
		}
	}
	return nil
}

// Backup returns the most popular of the other films already owned.
func (w *Week) Backup() *Film {
	var best *Film
	for i := range w.Films {
		f := &w.Films[i]
		if f.Owned && f.TMDB != w.Winner && (best == nil || len(f.Voters) > len(best.Voters)) {
			best = f
		}
	}
	return best
}

func (s *Store) Find(friday string) *Week {
	i := slices.IndexFunc(s.Weeks, func(w *Week) bool { return w.Friday == friday })
	if i < 0 {
		return nil
	}
	return s.Weeks[i]
}

// Current returns the week still in progress, if any.
func (s *Store) Current() *Week {
	if n := len(s.Weeks); n > 0 && !s.Weeks[n-1].Done() {
		return s.Weeks[n-1]
	}
	return nil
}

const (
	restLoser   = 8 * 7 * 24 * time.Hour
	restIgnored = 16 * 7 * 24 * time.Hour
	restWinner  = 52 * 7 * 24 * time.Hour
)

// Rested lists films offered too recently to offer again.
func (s *Store) Rested(now time.Time) map[int]bool {
	out := map[int]bool{}
	for _, w := range s.Weeks {
		if w.Phase == Missed {
			continue // nobody saw these
		}
		for _, f := range w.Films {
			rest := restLoser
			switch {
			case w.Winner == f.TMDB:
				rest = restWinner
			case w.Winner != 0 && len(f.Voters) == 0:
				rest = restIgnored
			}
			if now.Sub(w.Closes) < rest {
				out[f.TMDB] = true
			}
		}
	}
	return out
}
