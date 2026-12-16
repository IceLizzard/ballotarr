// Ballotarr picks five films a week for the household to vote on.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"time"
	_ "time/tzdata" // the final image has no time zones of its own

	"github.com/IceLizzard/ballotarr/internal/cycle"
	"github.com/IceLizzard/ballotarr/internal/discord"
	"github.com/IceLizzard/ballotarr/internal/jellyfin"
	"github.com/IceLizzard/ballotarr/internal/picker"
	"github.com/IceLizzard/ballotarr/internal/seerr"
	"github.com/IceLizzard/ballotarr/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "ballotarr:", err)
		os.Exit(1)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

const usage = `usage:
  ballotarr preview [-weeks 4] [-snapshot file]   show picks without posting
  ballotarr test-poll [-minutes 5]                post a short poll to Discord
  ballotarr test-download -film 98                request one film by TMDB ID, for real
  ballotarr run                                   run the weekly polls`

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	rating := fs.Float64("min-rating", 6.5, "lowest TMDB rating to offer")
	switch args[0] {
	case "preview":
		weeks := fs.Int("weeks", 4, "how many weeks to show")
		file := fs.String("snapshot", "", "read Jellyfin data from this file instead of the server")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		return preview(ctx, out, *weeks, *file, *rating)
	case "test-poll":
		minutes := fs.Int("minutes", 5, "how long to leave the poll open, up to 60")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *minutes < 1 || *minutes > 60 {
			return errors.New("-minutes must be from 1 to 60")
		}
		return testPoll(ctx, out, *minutes, *rating)
	case "test-download":
		film := fs.Int("film", 0, "TMDB ID of the film to download")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *film <= 0 {
			return errors.New("-film is required")
		}
		return testDownload(ctx, *film, *rating)
	case "run":
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		return serve(ctx, *rating)
	}
	return errors.New(usage)
}

func required(key string) (string, error) {
	if v := os.Getenv(key); v != "" {
		return v, nil
	}
	return "", errors.New(key + " is not set")
}

func seerrClient() (*seerr.Client, error) {
	key, err := required("BALLOTARR_SEERR_API_KEY")
	if err != nil {
		return nil, err
	}
	return seerr.New(env("BALLOTARR_SEERR_URL", "http://jellyseerr:5055"), key), nil
}

func jellyfinClient() (*jellyfin.Client, error) {
	key, err := required("BALLOTARR_JELLYFIN_API_KEY")
	if err != nil {
		return nil, err
	}
	return jellyfin.New(env("BALLOTARR_JELLYFIN_URL", "http://jellyfin:8096"), key), nil
}

// newPicker reads the latest history. An empty file means ask Jellyfin.
func newPicker(ctx context.Context, file string, rating float64) (*picker.Picker, error) {
	cat, err := seerrClient()
	if err != nil {
		return nil, err
	}
	var snap *jellyfin.Snapshot
	if file != "" {
		snap, err = jellyfin.LoadSnapshot(file)
	} else {
		var jf *jellyfin.Client
		if jf, err = jellyfinClient(); err != nil {
			return nil, err
		}
		snap, err = jf.Snapshot(ctx)
	}
	if err != nil {
		return nil, err
	}
	return picker.New(ctx, cat, snap, rating, time.Now())
}

// newCycle connects to Discord and checks the token before anything is due.
func newCycle(ctx context.Context, path string, rating float64) (*cycle.Cycle, error) {
	token, err := required("BALLOTARR_DISCORD_TOKEN")
	if err != nil {
		return nil, err
	}
	channel, err := required("BALLOTARR_DISCORD_CHANNEL_ID")
	if err != nil {
		return nil, err
	}
	library, err := jellyfinClient()
	if err != nil {
		return nil, err
	}
	requester, err := seerrClient()
	if err != nil {
		return nil, err
	}
	chat := discord.New(discord.API, token, channel)
	me, err := chat.Me(ctx)
	if err != nil {
		return nil, err
	}
	log.Printf("connected to Discord as %s", me.Name())
	st, err := store.Load(path)
	if err != nil {
		return nil, err
	}
	pick := func(ctx context.Context, monday time.Time, rested map[int]bool) ([]picker.Pick, error) {
		p, err := newPicker(ctx, "", rating)
		if err != nil {
			return nil, err
		}
		return p.Week(ctx, monday, rested)
	}
	return &cycle.Cycle{Store: st, Chat: chat, Pick: pick, Library: library, Requester: requester,
		PlayURL: os.Getenv("BALLOTARR_JELLYFIN_PUBLIC_URL")}, nil
}

// testPoll runs one whole vote in a few minutes. It saves nothing, so it can't
// affect the real weeks.
func testPoll(ctx context.Context, out io.Writer, minutes int, rating float64) error {
	c, err := newCycle(ctx, "", rating)
	if err != nil {
		return err
	}
	monday, _ := cycle.Window(time.Now())
	picks, err := c.Pick(ctx, monday, nil)
	if err != nil {
		return err
	}
	w := cycle.NewWeek("test", time.Now().Add(time.Duration(minutes)*time.Minute), picks)
	w.Test = true
	if err := c.Start(w); err != nil {
		return err
	}
	if err := c.Finish(ctx, w); err != nil {
		return err
	}
	for _, f := range w.Films {
		fmt.Fprintf(out, "%d  %s\n", len(f.Voters), f.Title)
	}
	fmt.Fprintf(out, "winner: %d %s\n", w.Winner, w.How)
	return nil
}

func testDownload(ctx context.Context, id int, rating float64) error {
	c, err := newCycle(ctx, "", rating)
	if err != nil {
		return err
	}
	cat, err := seerrClient()
	if err != nil {
		return err
	}
	d, err := cat.Movie(ctx, id)
	if err != nil {
		return err
	}
	return c.TestDownload(ctx, store.Film{TMDB: d.ID, Title: d.Title, Year: d.Year(), Runtime: d.Runtime})
}

const retryAfter = 15 * time.Minute

// serve sleeps until something is due, and only wakes early to retry.
func serve(ctx context.Context, rating float64) error {
	c, err := newCycle(ctx, env("BALLOTARR_STATE", "/data/ballotarr.json"), rating)
	if err != nil {
		return err
	}
	for {
		next, err := c.Step(ctx, time.Now())
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			next = time.Now().Add(retryAfter)
			log.Printf("failed, trying again at %s: %v", next.Format("15:04"), err)
		} else {
			log.Printf("nothing to do until %s", next.Format("Mon 2 Jan 15:04"))
		}
		if cycle.Sleep(ctx, next) != nil {
			return nil
		}
	}
}

func preview(ctx context.Context, out io.Writer, weeks int, file string, rating float64) error {
	p, err := newPicker(ctx, file, rating)
	if err != nil {
		return err
	}
	now := time.Now()
	fmt.Fprintf(out, "# Ballotarr preview\n\n%s\n", p.Summary())

	// The preview assumes no winners, so it rests every film it has shown.
	rested := map[int]bool{}
	monday := now.AddDate(0, 0, (8-int(now.Weekday()))%7)
	for range weeks {
		picks, err := p.Week(ctx, monday, rested)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "\n## Week of %s\n\n| Slot | Film | Runtime | Rating | Why |\n| --- | --- | --- | --- | --- |\n", monday.Format("2 January"))
		for _, k := range picks {
			f := k.Film
			rested[f.ID] = true
			fmt.Fprintf(out, "| %s | [%s (%d)](https://www.themoviedb.org/movie/%d) | %dh%02d | %.1f | %s |\n",
				k.Slot, f.Title, f.Year(), f.ID, f.Runtime/60, f.Runtime%60, f.Rating, k.Reason)
		}
		monday = monday.AddDate(0, 0, 7)
	}
	return nil
}
