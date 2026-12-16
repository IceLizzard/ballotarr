package cycle

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/IceLizzard/ballotarr/internal/store"
)

// decide picks the winner. A tie goes to whoever has gone longest without
// getting a film they voted for. If that's equal too, it's a coin toss, fixed
// by the week so a restart gives the same answer.
func decide(w *store.Week, past []*store.Week) (winner int, how string) {
	most := 0
	var tied []store.Film
	for _, f := range w.Films {
		switch n := len(f.Voters); {
		case n == 0 || n < most:
		case n > most:
			most, tied = n, []store.Film{f}
		default:
			tied = append(tied, f)
		}
	}
	if len(tied) == 0 {
		return 0, ""
	}
	if len(tied) == 1 {
		return tied[0].TMDB, ""
	}

	owed := 0
	var favoured []store.Film
	for _, f := range tied {
		longest := 0
		for _, v := range f.Voters {
			longest = max(longest, losses(v.ID, past))
		}
		switch {
		case longest > owed:
			owed, favoured = longest, []store.Film{f}
		case longest == owed:
			favoured = append(favoured, f)
		}
	}
	if len(favoured) == 1 {
		f := favoured[0]
		var names []string
		for _, v := range f.Voters {
			if losses(v.ID, past) == owed {
				names = append(names, v.Name)
			}
		}
		return f.TMDB, fmt.Sprintf("It was a tie, so it goes to %s, who missed out last time.", strings.Join(names, " and "))
	}
	h := fnv.New64a()
	h.Write([]byte(w.Friday))
	rng := rand.New(rand.NewPCG(h.Sum64(), uint64(len(favoured))))
	return favoured[rng.IntN(len(favoured))].TMDB, "It was a tie, so I tossed a coin."
}

// losses counts the weeks in a row, up to the latest, that someone voted and
// none of their choices won. Weeks they sat out don't count either way.
func losses(voter string, past []*store.Week) int {
	n := 0
	for _, w := range slices.Backward(past) {
		voted, won := false, false
		for _, f := range w.Films {
			if slices.ContainsFunc(f.Voters, func(v store.Voter) bool { return v.ID == voter }) {
				voted = true
				won = won || f.TMDB == w.Winner
			}
		}
		if won {
			break
		}
		if voted {
			n++
		}
	}
	return n
}
