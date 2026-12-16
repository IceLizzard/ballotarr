package picker

import (
	"math"
	"time"

	"github.com/IceLizzard/ballotarr/internal/history"
	"github.com/IceLizzard/ballotarr/internal/seerr"
)

// seed is a watched film and how much it should count.
type seed struct {
	film   *seerr.Details
	last   time.Time
	weight float64
	rank   map[int]int // recommended film -> position in Seerr's list
}

// taste is the share of weighted viewing that has each feature, from 0 to 1.
type taste struct {
	genre    map[int]float64
	language map[string]float64
	decade   map[int]float64
	keyword  map[int]float64
	director map[int]float64
}

// playWeight counts recent and finished films more, and dropped films
// slightly against. Someone may only have fallen asleep.
func playWeight(p history.Play, now time.Time) float64 {
	recency := 0.4 + 0.6*math.Exp(-now.Sub(p.Last).Hours()/24/240)
	switch {
	case p.Ticked:
		return recency
	case p.Watched:
		return 0.8 * recency
	case p.Started():
		return -0.15 * recency
	}
	return 0
}

func decade(year int) int { return year / 10 * 10 }

func newTaste(seeds []seed) taste {
	t := taste{map[int]float64{}, map[string]float64{}, map[int]float64{}, map[int]float64{}, map[int]float64{}}
	var total float64
	for _, s := range seeds {
		total += math.Max(0, s.weight)
	}
	if total == 0 {
		return t
	}
	for _, s := range seeds {
		w := s.weight / total
		for _, g := range s.film.GenreIDs {
			t.genre[g] += w
		}
		for _, k := range s.film.Keywords {
			t.keyword[k.ID] += w
		}
		for _, d := range s.film.Directors() {
			t.director[d] += w
		}
		t.language[s.film.Language] += w
		t.decade[decade(s.film.Year())] += w
	}
	return t
}

// genreMatch is the cosine similarity between a film's genres and the taste.
func (t taste) genreMatch(genres []int) float64 {
	if len(genres) == 0 {
		return 0
	}
	var dot, norm float64
	for _, w := range t.genre {
		norm += w * w
	}
	for _, g := range genres {
		dot += t.genre[g]
	}
	if norm == 0 {
		return 0
	}
	return math.Max(0, dot/math.Sqrt(norm*float64(len(genres))))
}

// favourites returns the n most-watched genres.
func (t taste) favourites(n int) []int {
	return topKeys(t.genre, n)
}

// similarity scores a film against one watched film, from 0 to 1.
func similarity(s seed, id int, genres []int, d *seerr.Details) float64 {
	var score float64
	if r, ok := s.rank[id]; ok {
		score += 0.5 / (1 + float64(r)/10)
	}
	mine := map[int]bool{}
	for _, g := range s.film.GenreIDs {
		mine[g] = true
	}
	shared := 0
	for _, g := range genres {
		if mine[g] {
			shared++
		}
	}
	if union := len(mine) + len(genres) - shared; union > 0 {
		score += 0.25 * float64(shared) / float64(union)
	}
	if d != nil {
		words := map[int]bool{}
		for _, k := range s.film.Keywords {
			words[k.ID] = true
		}
		n := 0
		for _, k := range d.Keywords {
			if words[k.ID] {
				n++
			}
		}
		score += math.Min(0.15, 0.04*float64(n))
		for _, a := range s.film.Directors() {
			for _, b := range d.Directors() {
				if a == b {
					return math.Min(1, score+0.1)
				}
			}
		}
	}
	return score
}
