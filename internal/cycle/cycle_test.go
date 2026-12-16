package cycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/IceLizzard/ballotarr/internal/discord"
	"github.com/IceLizzard/ballotarr/internal/picker"
	"github.com/IceLizzard/ballotarr/internal/seerr"
	"github.com/IceLizzard/ballotarr/internal/store"
)

var london, _ = time.LoadLocation("Europe/London")

func at(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, london) } // the 21st is a Monday

// chat is a pretend Discord. lose drops the reply to one kind of call.
type chat struct {
	polls, sent []string
	poll        *discord.Message
	votes       map[int][]string
	ended       int
	lose        string
	arrived     bool
	refuse      bool
	size        int64
	growth      int64 // added at every look, as during a copy
	requests    []int
}

func (c *chat) lost(what string) error {
	if c.lose == what {
		c.lose = ""
		return errors.New("connection lost")
	}
	return nil
}
func (c *chat) Send(_ context.Context, _, text string, _ []discord.Embed) (*discord.Message, error) {
	c.sent = append(c.sent, text)
	return &discord.Message{ID: "m"}, c.lost("send")
}
func (c *chat) SendPoll(_ context.Context, _, q string, as []discord.Answer, _ time.Duration) (*discord.Message, error) {
	c.polls = append(c.polls, q)
	var answers []string
	for i := range as {
		answers = append(answers, fmt.Sprintf(`{"answer_id":%d}`, i+1))
	}
	c.poll = &discord.Message{}
	json.Unmarshal([]byte(`{"id":"p","poll":{"answers":[`+strings.Join(answers, ",")+`]}}`), c.poll)
	if err := c.lost("poll"); err != nil {
		return nil, err
	}
	return c.poll, nil
}
func (c *chat) FindPoll(_ context.Context, q string) (*discord.Message, error) {
	if len(c.polls) > 0 && c.polls[len(c.polls)-1] == q {
		return c.poll, nil
	}
	return nil, nil
}
func (c *chat) EndPoll(context.Context, string, time.Time) error { c.ended++; return nil }
func (c *chat) Voters(_ context.Context, _ string, a int) ([]discord.User, error) {
	var us []discord.User
	for _, v := range c.votes[a] {
		us = append(us, discord.User{ID: v, Username: v})
	}
	return us, c.lost("voters")
}

func pick(context.Context, time.Time, map[int]bool) ([]picker.Pick, error) {
	var ps []picker.Pick
	for id := 1; id <= 5; id++ {
		ps = append(ps, picker.Pick{Slot: picker.SafeBet, Film: &seerr.Details{Runtime: 100,
			Film: seerr.Film{ID: id, Title: fmt.Sprint("Film ", id), Released: "2000-01-01"}}})
	}
	return ps, nil
}

// reload copies what a restart would see.
func reload(t *testing.T, path string, ch *chat) *Cycle {
	t.Helper()
	s, err := store.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return &Cycle{Store: s, Chat: ch, Pick: pick, Library: ch, Requester: ch, PlayURL: "https://play.example/",
		wait: func(context.Context, time.Duration) error { return nil }}
}

func (c *chat) Size(context.Context, string) (int64, error) {
	c.size += c.growth
	return c.size + 1, c.lost("size")
}

func (c *chat) Find(_ context.Context, id int) (string, error) {
	if c.arrived {
		return fmt.Sprint("item", id), nil
	}
	return "", c.lost("library")
}
func (c *chat) Request(_ context.Context, id int) error {
	if c.refuse {
		return errors.New("no")
	}
	c.requests = append(c.requests, id)
	return nil
}

func TestWholeWeek(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	ch := &chat{votes: map[int][]string{2: {"a", "b"}, 3: {"a"}}, arrived: true}
	for _, s := range []struct {
		now, next time.Time
		polls     int
	}{
		{at(21, 9), at(21, 19), 0},  // Monday morning: wait
		{at(21, 19), at(23, 20), 1}, // open
		{at(22, 12), at(23, 20), 1}, // restart mid-vote: no second poll
		{at(23, 20), at(25, 17), 1}, // close; it's owned, so wait for Friday
		{at(24, 12), at(25, 17), 1}, // restart after: nothing repeats
		{at(25, 17), at(28, 19), 1}, // ready, then wait for next Monday
	} {
		next, err := reload(t, path, ch).Step(context.Background(), s.now)
		if err != nil {
			t.Fatal(err)
		}
		if !next.Equal(s.next) || len(ch.polls) != s.polls {
			t.Errorf("at %s: next %s, %d polls; want %s, %d", s.now, next, len(ch.polls), s.next, s.polls)
		}
	}
	w := reload(t, path, ch).Store.Find("2026-12-25")
	if w == nil || w.Winner != 2 || w.Phase != store.Finished {
		t.Fatalf("week = %+v", w)
	}
	if len(ch.sent) != 3 || len(ch.requests) != 0 || !strings.Contains(ch.sent[1], "**Film 2 (2000)** wins with 2 votes") {
		t.Errorf("sent %q", ch.sent)
	}
	if !strings.Contains(ch.polls[0], "Friday 25 December") {
		t.Errorf("question was %q", ch.polls[0])
	}
}

func TestLostReplyDoesNotPostASecondPoll(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	ch := &chat{lose: "poll"}
	if _, err := reload(t, path, ch).Step(context.Background(), at(21, 19)); err == nil {
		t.Fatal("want an error")
	}
	if _, err := reload(t, path, ch).Step(context.Background(), at(21, 20)); err != nil {
		t.Fatal(err)
	}
	if len(ch.polls) != 1 {
		t.Errorf("posted %d polls", len(ch.polls))
	}
}

func TestFailedCountIsRetried(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.json")
	ch := &chat{votes: map[int][]string{1: {"a"}}}
	reload(t, path, ch).Step(context.Background(), at(21, 19))
	ch.lose = "voters"
	if _, err := reload(t, path, ch).Step(context.Background(), at(23, 20)); err == nil {
		t.Fatal("want an error")
	}
	if len(ch.sent) != 1 {
		t.Fatal("announced a result without counting every vote")
	}
	c := reload(t, path, ch)
	if _, err := c.Step(context.Background(), at(23, 21)); err != nil || c.Store.Weeks[0].Winner != 1 {
		t.Errorf("err %v, week %+v", err, c.Store.Weeks[0])
	}
}

func TestStartingTooLateWaits(t *testing.T) {
	for _, now := range []time.Time{at(23, 15), at(24, 1), at(27, 23)} {
		ch := &chat{}
		c := &Cycle{Store: &store.Store{}, Chat: ch, Pick: pick}
		next, err := c.Step(context.Background(), now)
		if err != nil || !next.Equal(at(28, 19)) || len(ch.polls) != 0 {
			t.Errorf("at %s: next %s, %d polls, err %v", now, next, len(ch.polls), err)
		}
	}
}

func TestWindowKeepsLocalTimeWhenClocksChange(t *testing.T) {
	opens, closes := Window(time.Date(2027, 3, 29, 1, 0, 0, 0, london)) // the day after clocks go forward
	if opens.Format(time.DateTime) != "2027-03-29 19:00:00" || closes.Format(time.DateTime) != "2027-03-31 20:00:00" {
		t.Errorf("window %s to %s", opens, closes)
	}
}

func week(winner int, votes map[int][]string) *store.Week {
	w := &store.Week{Friday: "2026-12-25", Winner: winner}
	for id := 1; id <= 5; id++ {
		f := store.Film{TMDB: id}
		for _, v := range votes[id] {
			f.Voters = append(f.Voters, store.Voter{ID: v, Name: v})
		}
		w.Films = append(w.Films, f)
	}
	return w
}

func TestDecide(t *testing.T) {
	split := map[int][]string{1: {"a"}, 2: {"b"}}
	aWon, bWon := week(1, split), week(2, split)
	tests := []struct {
		name  string
		votes map[int][]string
		past  []*store.Week
		want  int
		how   string
	}{
		{"most votes wins", map[int][]string{1: {"a"}, 4: {"a", "b"}}, nil, 4, ""},
		{"nobody voted", nil, nil, 0, ""},
		{"tie goes to last week's loser", split, []*store.Week{aWon}, 2, "goes to b"},
		{"only the latest streak counts", split, []*store.Week{aWon, aWon, bWon}, 1, "goes to a"},
		{"a skipped week doesn't reset it", split, []*store.Week{aWon, week(0, nil)}, 2, "goes to b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, how := decide(week(0, tt.votes), tt.past)
			if got != tt.want || !strings.Contains(how, tt.how) || (tt.how == "" && how != "") {
				t.Errorf("got %d %q, want %d %q", got, how, tt.want, tt.how)
			}
		})
	}
	first, how := decide(week(0, split), nil)
	again, _ := decide(week(0, split), nil)
	if first != again || (first != 1 && first != 2) || !strings.Contains(how, "coin") {
		t.Errorf("coin toss gave %d then %d, %q", first, again, how)
	}
}

func TestLabelFitsAndKeepsRuntime(t *testing.T) {
	l := label(store.Film{Title: "Dr. Strangelove or: How I Learned to Stop Worrying and Love the Bomb", Year: 1964, Runtime: 95})
	if utf8.RuneCountInString(l) != 55 || !strings.HasSuffix(l, "(1964) · 1h 35m") {
		t.Errorf("label %q", l)
	}
}

// waiting returns a week whose winner, film 2, still has to arrive.
func waiting(t *testing.T, ch *chat) (string, func(time.Time) time.Time) {
	path := filepath.Join(t.TempDir(), "s.json")
	ch.votes = map[int][]string{2: {"a", "b"}, 4: {"a"}}
	step := func(now time.Time) time.Time {
		t.Helper()
		next, err := reload(t, path, ch).Step(context.Background(), now)
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	step(at(21, 19))
	c := reload(t, path, ch)
	c.Store.Weeks[0].Films[2].Owned, c.Store.Weeks[0].Films[3].Owned = true, true
	c.Store.Save()
	return path, step
}

func TestLateFilmWarnsThenArrives(t *testing.T) {
	ch := &chat{}
	_, step := waiting(t, ch)
	if next := step(at(23, 20)); !next.Equal(at(23, 20).Add(checkEvery)) {
		t.Errorf("next check at %s", next)
	}
	step(at(24, 9))
	if len(ch.requests) != 1 || ch.requests[0] != 2 {
		t.Fatalf("requests %v, want film 2 once", ch.requests)
	}
	if next := step(at(24, 20).Add(-5 * time.Minute)); !next.Equal(at(24, 20)) {
		t.Errorf("should wake for Thursday's check, got %s", next)
	}
	step(at(24, 20))
	step(at(24, 21))
	if len(ch.sent) != 3 || !strings.Contains(ch.sent[2], "hasn't arrived") || !strings.Contains(ch.sent[2], "**Film 4") {
		t.Fatalf("want one warning naming film 4, sent %q", ch.sent)
	}
	ch.arrived = true
	step(at(25, 3))
	step(at(25, 17))
	if len(ch.sent) != 4 || !strings.Contains(ch.sent[3], "ready: **Film 2") || !strings.Contains(ch.sent[3], "https://play.example/web/#/details?id=item2") {
		t.Errorf("sent %q", ch.sent)
	}
}

func TestFilmStillCopyingIsNotReady(t *testing.T) {
	ch := &chat{}
	_, step := waiting(t, ch)
	step(at(23, 20))
	ch.arrived, ch.growth = true, 100
	// Neither Thursday's warning nor Friday's message should go out mid-copy.
	for _, now := range []time.Time{at(24, 20), at(25, 17)} {
		if next := step(now); !next.Equal(now.Add(copyCheck)) {
			t.Errorf("at %s: next look at %s", now, next)
		}
	}
	if len(ch.sent) != 2 {
		t.Fatalf("spoke too soon: %q", ch.sent)
	}
	ch.growth = 0
	step(at(25, 17).Add(copyCheck))
	if len(ch.sent) != 3 || !strings.Contains(ch.sent[2], "ready: **Film 2") {
		t.Errorf("sent %q", ch.sent)
	}
}

func TestFilmThatNeverArrives(t *testing.T) {
	ch := &chat{refuse: true}
	_, step := waiting(t, ch)
	step(at(23, 20))
	step(at(24, 20))
	if !strings.Contains(ch.sent[2], "couldn't request") {
		t.Errorf("warning was %q", ch.sent[2])
	}
	if next := step(at(25, 17)); !next.Equal(at(28, 19)) || !strings.Contains(ch.sent[3], "didn't arrive") {
		t.Errorf("next %s, sent %q", next, ch.sent)
	}
}

func TestDownAllFridayStaysQuiet(t *testing.T) {
	ch := &chat{}
	path, step := waiting(t, ch)
	step(at(23, 20))
	if next := step(at(26, 9)); !next.Equal(at(28, 19)) || len(ch.sent) != 2 {
		t.Errorf("next %s, sent %q", next, ch.sent)
	}
	if w := reload(t, path, ch).Store.Current(); w != nil {
		t.Errorf("week still running: %+v", w)
	}
}
