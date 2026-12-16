// Package cycle runs the week: pick films, hold the vote, then get the winner
// ready for Friday.
//
// Each step is saved before the next begins, so a restart carries on from the
// right place without posting twice.
package cycle

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/IceLizzard/ballotarr/internal/discord"
	"github.com/IceLizzard/ballotarr/internal/picker"
	"github.com/IceLizzard/ballotarr/internal/store"
)

const (
	openDay, openHour   = time.Monday, 19
	closeDay, closeHour = time.Wednesday, 20
	// Starting up later than this before closing leaves too little time to
	// vote, so wait for next week.
	shortestVote = 6 * time.Hour
	// How often to look for a film that's downloading, or retry a request.
	checkEvery = 15 * time.Minute
	// Jellyfin lists a film as soon as copying starts. If its file hasn't
	// grown over this long, the copy has finished.
	settleTime = time.Minute
)

// Chat is the part of Discord the cycle uses.
type Chat interface {
	Send(ctx context.Context, nonce, text string, embeds []discord.Embed) (*discord.Message, error)
	SendPoll(ctx context.Context, nonce, question string, answers []discord.Answer, open time.Duration) (*discord.Message, error)
	FindPoll(ctx context.Context, question string) (*discord.Message, error)
	EndPoll(ctx context.Context, message string, now time.Time) error
	Voters(ctx context.Context, message string, answer int) ([]discord.User, error)
}

// Library says whether a film has arrived, as Jellyfin's ID or "".
type Library interface {
	Find(ctx context.Context, tmdb int) (string, error)
	// Size is the file's current size, which grows while it's being copied.
	Size(ctx context.Context, item string) (int64, error)
}

// Requester starts a download. Asking twice for one film must be harmless.
type Requester interface {
	Request(ctx context.Context, tmdb int) error
}

// PickFunc chooses films for the week starting on a Monday.
type PickFunc func(ctx context.Context, monday time.Time, rested map[int]bool) ([]picker.Pick, error)

type Cycle struct {
	Store *store.Store
	Chat  Chat
	Pick  PickFunc
	Library
	Requester
	// PlayURL is Jellyfin's address for viewers. Without it, messages have no link.
	PlayURL string

	wait func(context.Context, time.Duration) error // replaced in tests
}

// slotEmoji makes the poll options easy to tell apart.
var slotEmoji = map[string]string{
	string(picker.Because): "🔁", string(picker.SafeBet): "🎯", string(picker.Shelf): "📀",
	string(picker.SideStep): "🧭", string(picker.Wildcard): "🃏",
}

// Window returns when voting opens and closes in the week containing now.
func Window(now time.Time) (opens, closes time.Time) {
	sinceMonday := (int(now.Weekday()) + 6) % 7
	at := func(day time.Weekday, hour int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day()-sinceMonday+int(day-time.Monday), hour, 0, 0, 0, now.Location())
	}
	return at(openDay, openHour), at(closeDay, closeHour)
}

// Step does everything due now and returns when to look again.
func (c *Cycle) Step(ctx context.Context, now time.Time) (time.Time, error) {
	for {
		w := c.Store.Current()
		if w == nil {
			opens, closes := Window(now)
			if now.Before(opens) {
				return opens, nil
			}
			friday := closes.AddDate(0, 0, 2).Format(time.DateOnly)
			if closes.Sub(now) < shortestVote || c.Store.Find(friday) != nil {
				next, _ := Window(now.AddDate(0, 0, 7))
				return next, nil
			}
			picks, err := c.Pick(ctx, opens, c.Store.Rested(now))
			if err != nil {
				return time.Time{}, err
			}
			if err := c.add(NewWeek(friday, closes, picks)); err != nil {
				return time.Time{}, err
			}
			continue
		}
		next, err := c.advance(ctx, w, now)
		if err != nil {
			return time.Time{}, fmt.Errorf("week of %s: %w", w.Friday, err)
		}
		if !next.IsZero() {
			return next, nil
		}
	}
}

func (c *Cycle) add(w *store.Week) error {
	c.Store.Weeks = append(c.Store.Weeks, w)
	if err := c.Store.Save(); err != nil {
		c.Store.Weeks = c.Store.Weeks[:len(c.Store.Weeks)-1]
		return err
	}
	return nil
}

// Start begins a week by hand. Test polls use it.
func (c *Cycle) Start(w *store.Week) error { return c.add(w) }

// Finish takes one week through to its announcement.
func (c *Cycle) Finish(ctx context.Context, w *store.Week) error {
	for !w.Done() {
		next, err := c.advance(ctx, w, time.Now())
		if err != nil {
			return err
		}
		if err := Sleep(ctx, next); err != nil {
			return err
		}
	}
	return nil
}

// Sleep waits until a clock time. It checks in hourly because a long timer
// drifts if the clock is corrected or the machine is suspended.
func Sleep(ctx context.Context, until time.Time) error {
	for {
		// Dropping the monotonic reading compares real clock times.
		left := until.Round(0).Sub(time.Now().Round(0))
		if left <= 0 {
			return nil
		}
		select {
		case <-time.After(min(left, time.Hour)):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// NewWeek turns picks into a week ready to post.
func NewWeek(friday string, closes time.Time, picks []picker.Pick) *store.Week {
	w := &store.Week{Friday: friday, Phase: store.Picked, Closes: closes}
	for _, p := range picks {
		f := p.Film
		w.Films = append(w.Films, store.Film{
			TMDB: f.ID, Title: f.Title, Year: f.Year(), Runtime: f.Runtime, Rating: f.Rating, Poster: f.Poster,
			Overview: f.Overview, Slot: string(p.Slot), Reason: p.Reason, Owned: p.Owned,
		})
	}
	return w
}

// advance does the week's next piece of work and saves it. It returns when to
// come back, or zero to carry straight on.
func (c *Cycle) advance(ctx context.Context, w *store.Week, now time.Time) (time.Time, error) {
	var next time.Time
	switch w.Phase {
	case store.Picked:
		if !now.Before(w.Closes) {
			w.Phase = store.Missed
			break
		}
		if err := c.post(ctx, w, now); err != nil {
			return next, err
		}
		w.Phase = store.Open
	case store.Open:
		if now.Before(w.Closes) {
			return w.Closes, nil
		}
		if err := c.count(ctx, w, now); err != nil {
			return next, err
		}
		w.Phase = store.Closed
	case store.Closed:
		if _, err := c.Chat.Send(ctx, nonce(w, "r"), result(w), nil); err != nil {
			return next, err
		}
		w.Phase = store.Waiting
		if w.Winner == 0 || w.Test {
			w.Phase = store.Finished
		}
	case store.Waiting:
		var err error
		if next, err = c.prepare(ctx, w, now); err != nil {
			return next, err
		}
	}
	return next, c.Store.Save()
}

func (c *Cycle) post(ctx context.Context, w *store.Week, now time.Time) error {
	q := question(w)
	// The last run may have stopped after posting but before saving.
	m, err := c.Chat.FindPoll(ctx, q)
	if err != nil {
		return err
	}
	if m == nil {
		if _, err := c.Chat.Send(ctx, nonce(w, "f"), intro(w), embeds(w)); err != nil {
			return err
		}
		var answers []discord.Answer
		for _, f := range w.Films {
			answers = append(answers, discord.Answer{Text: label(f), Emoji: slotEmoji[f.Slot]})
		}
		if m, err = c.Chat.SendPoll(ctx, nonce(w, "p"), q, answers, w.Closes.Sub(now)); err != nil {
			return err
		}
	}
	if len(m.Poll.Answers) != len(w.Films) {
		return fmt.Errorf("the poll has %d options but there are %d films", len(m.Poll.Answers), len(w.Films))
	}
	w.Poll = m.ID
	for i := range w.Films {
		w.Films[i].Answer = m.Poll.Answers[i].ID
	}
	return nil
}

func (c *Cycle) count(ctx context.Context, w *store.Week, now time.Time) error {
	if err := c.Chat.EndPoll(ctx, w.Poll, now); err != nil {
		return err
	}
	for i := range w.Films {
		users, err := c.Chat.Voters(ctx, w.Poll, w.Films[i].Answer)
		if err != nil {
			return err
		}
		w.Films[i].Voters = nil
		for _, u := range users {
			w.Films[i].Voters = append(w.Films[i].Voters, store.Voter{ID: u.ID, Name: u.Name()})
		}
	}
	var past []*store.Week
	for _, p := range c.Store.Weeks {
		if p != w {
			past = append(past, p)
		}
	}
	w.Winner, w.How = decide(w, past)
	return nil
}

// nonce labels a message so Discord can drop an accidental repeat.
func nonce(w *store.Week, part string) string {
	if w.Test {
		return fmt.Sprintf("bt-%d-%s", w.Closes.Unix(), part)
	}
	return "b-" + w.Friday + "-" + part
}

func question(w *store.Week) string {
	if w.Test {
		return "Test poll " + w.Closes.Format("15:04:05") + ": which would you happily watch?"
	}
	day, _ := time.Parse(time.DateOnly, w.Friday)
	return "Film night, " + day.Format("Friday 2 January") + ": which would you happily watch?"
}

func intro(w *store.Week) string {
	s := "**Film night picks**\n"
	if w.Test {
		s = "**Test poll.** Nothing will be downloaded.\n"
	}
	return s + fmt.Sprintf("Tick every film you'd happily watch. Voting closes <t:%d:F>.", w.Closes.Unix())
}

func embeds(w *store.Week) []discord.Embed {
	var out []discord.Embed
	for _, f := range w.Films {
		where := "Not in the library yet"
		if f.Owned {
			where = "Ready to watch"
		}
		e := discord.Embed{
			Title: discord.Shorten(fmt.Sprintf("%s %s (%d)", slotEmoji[f.Slot], f.Title, f.Year), 256),
			URL:   fmt.Sprintf("https://www.themoviedb.org/movie/%d", f.TMDB),
			Description: fmt.Sprintf("%s · ★ %.1f · %s\n*%s*\n\n%s", length(f.Runtime), f.Rating, where, f.Reason,
				discord.Shorten(f.Overview, 220)),
		}
		if strings.HasPrefix(f.Poster, "/") {
			e.Thumbnail = &discord.Image{URL: "https://image.tmdb.org/t/p/w342" + f.Poster}
		}
		out = append(out, e)
	}
	return out
}

// label keeps the year and runtime visible by shortening only the title.
func label(f store.Film) string {
	tail := fmt.Sprintf(" (%d) · %s", f.Year, length(f.Runtime))
	return discord.Shorten(f.Title, 55-len([]rune(tail))) + tail
}

func length(minutes int) string {
	if minutes < 60 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%dh %02dm", minutes/60, minutes%60)
}

func result(w *store.Week) string {
	for _, f := range w.Films {
		if f.TMDB != w.Winner {
			continue
		}
		votes := fmt.Sprintf("%d votes", len(f.Voters))
		if len(f.Voters) == 1 {
			votes = "1 vote"
		}
		s := fmt.Sprintf("🏆 **%s (%d)** wins with %s.", f.Title, f.Year, votes)
		if w.How != "" {
			s += " " + w.How
		}
		if w.Test {
			return s + "\nThis was a test, so nothing will be downloaded."
		}
		if f.Owned {
			return s + "\nIt's already in the library, ready for Friday."
		}
		s += "\nI'll get it ready for Friday."
		return s
	}
	return "Nobody voted, so there's no film chosen this time."
}
