// Package picker chooses the five films for a week's poll.
package picker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/IceLizzard/ballotarr/internal/history"
	"github.com/IceLizzard/ballotarr/internal/jellyfin"
	"github.com/IceLizzard/ballotarr/internal/seerr"
)

type Slot string

const (
	SafeBet  Slot = "Safe bet"
	Because  Slot = "Because you watched"
	Shelf    Slot = "Already on the shelf"
	SideStep Slot = "Side step"
	Wildcard Slot = "Wildcard"
)

type Pick struct {
	Slot   Slot
	Film   *seerr.Details
	Reason string
	Owned  bool
}

// Catalogue is the part of Seerr the picker uses.
type Catalogue interface {
	Movie(ctx context.Context, id int) (*seerr.Details, error)
	Recommendations(ctx context.Context, id int) ([]seerr.Film, error)
	Discover(ctx context.Context, q map[string]string) ([]seerr.Film, error)
	FindByTitle(ctx context.Context, title string, by time.Time) (*seerr.Film, error)
	EarlierParts(ctx context.Context, collection int, released string) ([]int, error)
}

const (
	minVotes         = 500 // below this a rating means little
	safeRating       = 7.0 // a safe bet should be one
	surpriseRating   = 7.2 // side steps and wildcards need to earn their place
	surpriseVotes    = 800
	famousVotes      = 12000 // more votes than this and you've surely heard of it
	rare             = 0.08  // a feature in less than this share of viewing is unusual for you
	sampleFrom       = 10    // each slot draws from its best few, so weeks differ
	maxSharingGenre  = 3
	leadFilms        = 5
	tvMovie          = 10770 // TMDB's genre for TV specials
	detailCandidates = 80
)

type candidate struct {
	film    seerr.Film
	details *seerr.Details
	owned   bool
	fit     float64
}

type Picker struct {
	cat       Catalogue
	minRating float64
	seeds     []seed
	taste     taste
	watched   map[int]bool
	dropped   map[int]bool // started but not finished, so still worth offering
	pool      map[int]*candidate
	owned     map[int]bool
}

// New studies the household's history and gathers everything worth offering.
func New(ctx context.Context, cat Catalogue, snap *jellyfin.Snapshot, minRating float64, now time.Time) (*Picker, error) {
	p := &Picker{cat: cat, minRating: minRating, watched: map[int]bool{}, dropped: map[int]bool{}, pool: map[int]*candidate{}, owned: map[int]bool{}}
	for _, f := range snap.Films {
		if id := f.TMDB(); id != 0 {
			p.owned[id] = true
		}
	}
	if err := p.learn(ctx, history.Derive(snap), now); err != nil {
		return nil, err
	}
	if err := p.gather(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

// learn turns plays into weighted seeds and a taste profile.
func (p *Picker) learn(ctx context.Context, plays []history.Play, now time.Time) error {
	for _, play := range plays {
		w := playWeight(play, now)
		if w == 0 {
			continue
		}
		id := play.TMDB
		if id == 0 {
			f, err := p.cat.FindByTitle(ctx, play.Title, play.Last)
			if err != nil {
				return err
			}
			if f == nil {
				continue
			}
			id = f.ID
		}
		if p.watched[id] || (p.dropped[id] && !play.Watched) {
			continue // a second copy of the same film
		}
		if play.Watched {
			p.watched[id] = true
			delete(p.dropped, id)
			p.seeds = slices.DeleteFunc(p.seeds, func(s seed) bool { return s.film.ID == id })
		} else {
			p.dropped[id] = true
		}
		p.seeds = append(p.seeds, seed{last: play.Last, weight: w, film: &seerr.Details{Film: seerr.Film{ID: id}}})
	}
	if !slices.ContainsFunc(p.seeds, func(s seed) bool { return s.weight > 0 }) {
		return errors.New("nobody has watched a film yet, so there is nothing to base picks on")
	}
	err := each(len(p.seeds), func(i int) error {
		s := &p.seeds[i]
		d, err := p.cat.Movie(ctx, s.film.ID)
		if err != nil {
			return err
		}
		s.film, s.rank = d, map[int]int{}
		return nil
	})
	if err != nil {
		return err
	}
	p.taste = newTaste(p.seeds)
	return nil
}

// gather fills the pool from recommendations, the unplayed shelf and discovery.
func (p *Picker) gather(ctx context.Context) error {
	var mu sync.Mutex
	add := func(f seerr.Film) {
		mu.Lock()
		defer mu.Unlock()
		// Seerr may track films that never arrived, so Jellyfin decides what's owned.
		if p.watched[f.ID] || p.pool[f.ID] != nil || (f.Tracked() && !p.owned[f.ID]) {
			return
		}
		p.pool[f.ID] = &candidate{film: f, owned: p.owned[f.ID]}
	}
	var jobs []func() error
	for i := range p.seeds {
		s := &p.seeds[i]
		if s.weight <= 0 {
			continue
		}
		jobs = append(jobs, func() error {
			fs, err := p.cat.Recommendations(ctx, s.film.ID)
			for r, f := range fs {
				s.rank[f.ID] = r
				add(f)
			}
			return err
		})
	}
	for id := range p.owned {
		if p.watched[id] {
			continue
		}
		jobs = append(jobs, func() error {
			d, err := p.cat.Movie(ctx, id)
			if err != nil {
				return err
			}
			add(d.Film)
			return nil
		})
	}
	for _, q := range p.discoveries() {
		jobs = append(jobs, func() error {
			fs, err := p.cat.Discover(ctx, q)
			for _, f := range fs {
				add(f)
			}
			return err
		})
	}
	if err := each(len(jobs), func(i int) error { return jobs[i]() }); err != nil {
		return err
	}

	// Full details sharpen the score, but only the front-runners need them.
	all := p.ranked(func(c *candidate) float64 { p.score(c); return c.fit })
	return each(min(len(all), detailCandidates), func(i int) error {
		c := all[i]
		if err := p.fill(ctx, c); err != nil {
			return err
		}
		p.score(c)
		return nil
	})
}

// discoveries are searches for well-rated films outside the usual viewing.
func (p *Picker) discoveries() []map[string]string {
	base := func(genre int, votes string) map[string]string {
		return map[string]string{
			"page": "1", "sortBy": "vote_average.desc", "voteCountGte": votes,
			"voteAverageGte": fmt.Sprint(surpriseRating), "genre": fmt.Sprint(genre),
		}
	}
	var out []map[string]string
	for _, g := range sortedKeys(genreNames) {
		for _, page := range []string{"1", "2", "3"} {
			q := base(g, "1500")
			q["page"] = page
			out = append(out, q)
		}
	}
	for _, g := range p.taste.favourites(3) {
		for _, lang := range sortedKeys(languageNames) {
			if p.taste.language[lang] < rare {
				q := base(g, "800")
				q["language"] = lang
				out = append(out, q)
			}
		}
		q := base(g, "1500")
		q["primaryReleaseDateLte"] = "1985-12-31"
		out = append(out, q)
	}
	return out
}

func (p *Picker) fill(ctx context.Context, c *candidate) error {
	if c.details != nil {
		return nil
	}
	d, err := p.cat.Movie(ctx, c.film.ID)
	if err != nil {
		return err
	}
	c.details = d
	return nil
}

// score rates how well a film fits the household, from 0 to about 1.
func (p *Picker) score(c *candidate) {
	var support float64
	for _, s := range p.seeds {
		if r, ok := s.rank[c.film.ID]; ok {
			support += s.weight / (1 + float64(r)/10)
		}
	}
	// Each extra recommendation adds less than the last.
	support = support / (support + 1)
	var detail float64
	if c.details != nil {
		for _, k := range c.details.Keywords {
			detail += p.taste.keyword[k.ID]
		}
		for _, d := range c.details.Directors() {
			detail += 2 * p.taste.director[d]
		}
	}
	c.fit = 0.45*support + 0.3*p.taste.genreMatch(c.film.GenreIDs) + 0.1*clamp(detail, 0, 1) + 0.15*quality(c.film)
}

func quality(f seerr.Film) float64 { return clamp((f.Rating-6)/2.5, 0, 1) }

// lesserKnown films have enough votes to trust but aren't ones everybody knows.
func lesserKnown(f seerr.Film) bool { return f.Votes >= surpriseVotes && f.Votes <= famousVotes }

// Week picks five films. The same week and history always give the same five,
// as long as TMDB's own data hasn't moved. rested films are skipped.
func (p *Picker) Week(ctx context.Context, monday time.Time, rested map[int]bool) ([]Pick, error) {
	y, w := monday.ISOWeek()
	rng := rand.New(rand.NewPCG(uint64(y), uint64(w)))
	var picks []Pick
	for _, slot := range []Slot{Because, SafeBet, Shelf, SideStep, Wildcard} {
		pick, err := p.fillSlot(ctx, slot, rng, monday, rested, picks)
		if err != nil {
			return nil, err
		}
		if pick != nil {
			picks = append(picks, *pick)
		}
	}
	if len(picks) < 3 {
		return nil, fmt.Errorf("only found %d films that meet the rules", len(picks))
	}
	return picks, nil
}

func (p *Picker) fillSlot(ctx context.Context, slot Slot, rng *rand.Rand, now time.Time, rested map[int]bool, chosen []Pick) (*Pick, error) {
	_, week := now.ISOWeek()
	if slot == Because {
		// If this week's lead film has nothing suitable, pass to the next.
		for turn := range leadFilms {
			if pick, err := p.choose(ctx, slot, week+turn, rng, now, rested, chosen); pick != nil || err != nil {
				return pick, err
			}
		}
		return nil, nil
	}
	return p.choose(ctx, slot, week, rng, now, rested, chosen)
}

func (p *Picker) choose(ctx context.Context, slot Slot, turn int, rng *rand.Rand, now time.Time, rested map[int]bool, chosen []Pick) (*Pick, error) {
	score, reason := p.rules(slot, turn, rng)
	options := p.ranked(func(c *candidate) float64 {
		if rested[c.film.ID] || c.film.Rating < p.minRating || c.film.Votes < minVotes || slices.Contains(c.film.GenreIDs, tvMovie) {
			return 0
		}
		return score(c)
	})
	for len(options) > 0 {
		i := draw(rng, options[:min(len(options), sampleFrom)], score)
		c := options[i]
		options = slices.Delete(options, i, i+1)
		ok, err := p.allowed(ctx, c, now, chosen)
		if err != nil {
			return nil, err
		}
		if ok {
			why := reason(c)
			if p.dropped[c.film.ID] {
				why += ". You started it but never finished"
			}
			return &Pick{slot, c.details, why, c.owned}, nil
		}
	}
	return nil, nil
}

// rules gives a slot its scoring, where 0 means not eligible, and its explanation.
func (p *Picker) rules(slot Slot, turn int, rng *rand.Rand) (func(*candidate) float64, func(*candidate) string) {
	switch slot {
	case SafeBet:
		return func(c *candidate) float64 {
				if c.owned || c.film.Rating < safeRating {
					return 0
				}
				return c.fit
			}, func(c *candidate) string {
				if names := p.supporters(c.film.ID); len(names) > 0 {
					return "Recommended for people who liked " + join(names)
				}
				return "A close match for your usual genres"
			}
	case Because:
		// The five most recent films take turns, so one can't lead every week.
		recent := slices.Clone(p.seeds)
		recent = slices.DeleteFunc(recent, func(s seed) bool { return s.weight <= 0 || len(s.rank) == 0 })
		slices.SortStableFunc(recent, func(a, b seed) int { return b.last.Compare(a.last) })
		if len(recent) == 0 {
			return func(*candidate) float64 { return 0 }, nil
		}
		s := recent[turn%min(leadFilms, len(recent))]
		return func(c *candidate) float64 {
				if _, ok := s.rank[c.film.ID]; !ok || c.owned {
					return 0
				}
				return similarity(s, c.film.ID, c.film.GenreIDs, c.details) * (0.4 + 0.6*quality(c.film))
			}, func(*candidate) string {
				return "Because you watched " + s.film.Title
			}
	case Shelf:
		return func(c *candidate) float64 {
				if !c.owned {
					return 0
				}
				return c.fit
			}, func(c *candidate) string {
				if names := p.supporters(c.film.ID); len(names) > 0 {
					return "You own it and haven't watched it. Goes with " + join(names)
				}
				return "You own it and haven't watched it"
			}
	case SideStep:
		base := func(c *candidate) float64 {
			if c.film.Rating < surpriseRating || !lesserKnown(c.film) ||
				p.sharedGenre(c) == "" || p.unusual(c) == "" {
				return 0
			}
			return 0.5*p.taste.genreMatch(c.film.GenreIDs) + 0.5*clamp((c.film.Rating-6.5)/2, 0, 1)
		}
		// Take turns between kinds of unusual, or the biggest group, such as
		// Japanese animation, wins every week.
		kinds := map[string]bool{}
		for _, c := range p.pool {
			if base(c) > 0 {
				kinds[p.unusualKind(c)] = true
			}
		}
		var lead string
		if all := sortedKeys(kinds); len(all) > 0 {
			// The same shuffle every week, so each kind gets its turn.
			rand.New(rand.NewPCG(1, 1)).Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
			lead = all[turn%len(all)]
		}
		return func(c *candidate) float64 {
				if v := base(c); p.unusualKind(c) == lead {
					return v
				} else {
					return v / 100 // only if the lead kind has nothing left
				}
			}, func(c *candidate) string {
				return fmt.Sprintf("You like %s, but this one is %s", p.sharedGenre(c), p.unusual(c))
			}
	default:
		return func(c *candidate) float64 {
				if c.film.Rating < surpriseRating || !lesserKnown(c.film) ||
					c.owned || p.sharedGenre(c) != "" {
					return 0
				}
				// Flat scoring keeps the draw wide. Quality only nudges it.
				return 0.5 + 0.1*clamp((c.film.Rating-7)/2, 0, 1) + 0.4*rng.Float64()
			}, func(c *candidate) string {
				return fmt.Sprintf("None of your usual genres, but rated %.1f by %s people", c.film.Rating, thousands(c.film.Votes))
			}
	}
}

// allowed makes the checks that need full details, and keeps the five varied.
func (p *Picker) allowed(ctx context.Context, c *candidate, now time.Time, chosen []Pick) (bool, error) {
	if err := p.fill(ctx, c); err != nil {
		return false, err
	}
	d := c.details
	if !c.owned && !d.HomeReleased(now) {
		return false, nil
	}
	sharing := map[int]int{}
	for _, o := range chosen {
		if o.Film.ID == d.ID || (d.Collection != nil && o.Film.Collection != nil && d.Collection.ID == o.Film.Collection.ID) {
			return false, nil
		}
		for _, g := range o.Film.GenreIDs {
			sharing[g]++
		}
	}
	for _, g := range d.GenreIDs {
		if sharing[g] >= maxSharingGenre {
			return false, nil
		}
	}
	if d.Collection != nil {
		// Never offer a sequel before the films that lead up to it.
		earlier, err := p.cat.EarlierParts(ctx, d.Collection.ID, d.Released)
		if err != nil {
			return false, err
		}
		for _, id := range earlier {
			if !p.watched[id] {
				return false, nil
			}
		}
	}
	return true, nil
}

func (p *Picker) sharedGenre(c *candidate) string {
	for _, g := range p.taste.favourites(3) {
		if slices.Contains(c.film.GenreIDs, g) {
			return strings.ToLower(genreNames[g])
		}
	}
	return ""
}

// unusual names the one thing about a film that the household rarely watches.
func (p *Picker) unusual(c *candidate) string {
	if name := languageNames[c.film.Language]; name != "" && p.taste.language[c.film.Language] < rare {
		return "in " + name
	}
	if y := c.film.Year(); y > 0 && y < 1990 && p.taste.decade[decade(y)] < rare {
		return fmt.Sprintf("from %d", y)
	}
	for _, g := range c.film.GenreIDs {
		if n := genreNames[g]; n != "" && p.taste.genre[g] < rare {
			return "also " + genreArticle[g]
		}
	}
	return ""
}

// unusualKind groups unusual films by language, decade or genre.
func (p *Picker) unusualKind(c *candidate) string {
	u := p.unusual(c)
	if strings.HasPrefix(u, "from ") {
		return fmt.Sprint(decade(c.film.Year()))
	}
	return u
}

// supporters names up to two watched films that led to this one.
func (p *Picker) supporters(id int) []string {
	type hit struct {
		title string
		score float64
	}
	var hits []hit
	for _, s := range p.seeds {
		if r, ok := s.rank[id]; ok && s.weight > 0 {
			hits = append(hits, hit{s.film.Title, s.weight / (1 + float64(r)/10)})
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	var out []string
	for _, h := range hits[:min(2, len(hits))] {
		out = append(out, h.title)
	}
	return out
}

// Summary describes the taste profile for the dry run.
func (p *Picker) Summary() string {
	var genres, titles []string
	for _, g := range p.taste.favourites(5) {
		genres = append(genres, fmt.Sprintf("%s %.0f%%", genreNames[g], 100*p.taste.genre[g]))
	}
	watched, dropped := 0, 0
	for _, s := range p.seeds {
		if s.weight > 0 {
			watched++
			titles = append(titles, s.film.Title)
		} else {
			dropped++
		}
	}
	slices.Sort(titles)
	return fmt.Sprintf("Based on %d watched and %d dropped films, with %d to choose from. Top genres: %s.\n\nCounted as watched: %s.",
		watched, dropped, len(p.pool), strings.Join(genres, ", "), strings.Join(titles, ", "))
}

// ranked lists candidates scoring above zero, best first. Ties go by ID so
// map order can't change the result.
func (p *Picker) ranked(score func(*candidate) float64) []*candidate {
	type scored struct {
		c *candidate
		v float64
	}
	var all []scored
	for _, id := range sortedKeys(p.pool) {
		if v := score(p.pool[id]); v > 0 {
			all = append(all, scored{p.pool[id], v})
		}
	}
	slices.SortStableFunc(all, func(a, b scored) int { return cmp.Compare(b.v, a.v) })
	out := make([]*candidate, len(all))
	for i, s := range all {
		out[i] = s.c
	}
	return out
}

// draw picks an index at random, strongly favouring higher scores.
func draw(rng *rand.Rand, cs []*candidate, score func(*candidate) float64) int {
	weights := make([]float64, len(cs))
	var total float64
	for i, c := range cs {
		weights[i] = math.Pow(score(c), 3)
		total += weights[i]
	}
	at := rng.Float64() * total
	for i, w := range weights {
		if at -= w; at <= 0 {
			return i
		}
	}
	return len(cs) - 1
}
