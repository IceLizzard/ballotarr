package cycle

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/IceLizzard/ballotarr/internal/store"
)

// deadlines returns Thursday's check, film time on Friday, and the end of
// Friday, after which there's no point saying anything.
func deadlines(w *store.Week) (check, film, over time.Time) {
	at := func(days, hour int) time.Time {
		c := w.Closes
		return time.Date(c.Year(), c.Month(), c.Day()+days, hour, 0, 0, 0, c.Location())
	}
	return at(1, 20), at(2, 17), at(3, 0)
}

// prepare requests the winner, watches for it, and keeps people informed.
func (c *Cycle) prepare(ctx context.Context, w *store.Week, now time.Time) (time.Time, error) {
	check, film, over := deadlines(w)
	if !now.Before(over) {
		w.Phase = store.Finished
		return time.Time{}, nil
	}

	// Look again on Friday even if it arrived earlier, in case it was deleted.
	if w.Item == "" || !now.Before(film) {
		item, err := c.Find(ctx, w.Winner)
		if err != nil {
			return time.Time{}, err
		}
		w.Item = item
	}
	if w.Item == "" && !w.Requested {
		// Carry on if this fails, so Thursday's warning still goes out.
		if err := c.Request(ctx, w.Winner); err != nil {
			log.Printf("couldn't request %s: %v", w.Won().Title, err)
		} else {
			w.Requested = true
			if err := c.Store.Save(); err != nil {
				return time.Time{}, err
			}
		}
	}

	if !now.Before(film) {
		if _, err := c.Chat.Send(ctx, nonce(w, "y"), c.friday(w), nil); err != nil {
			return time.Time{}, err
		}
		w.Phase = store.Finished
		return time.Time{}, nil
	}
	if w.Item != "" {
		return film, nil
	}
	if !now.Before(check) {
		if !w.Warned {
			if _, err := c.Chat.Send(ctx, nonce(w, "t"), thursday(w), nil); err != nil {
				return time.Time{}, err
			}
			w.Warned = true
		}
		check = film
	}
	if soon := now.Add(checkEvery); soon.Before(check) {
		return soon, nil
	}
	return check, nil
}

func thursday(w *store.Week) string {
	f := w.Won()
	s := fmt.Sprintf("⏳ **%s** hasn't arrived yet. ", f.Title)
	if w.Requested {
		s += "It may still make it by tomorrow."
	} else {
		s += "I couldn't request it from Seerr, so that needs a look."
	}
	return s + backup(w)
}

func (c *Cycle) friday(w *store.Week) string {
	f := w.Won()
	if w.Item == "" {
		return fmt.Sprintf("😔 **%s** didn't arrive in time.%s", f.Title, backup(w))
	}
	return c.ready(f, w.Item)
}

func (c *Cycle) ready(f *store.Film, item string) string {
	s := fmt.Sprintf("🍿 Tonight's film is ready: **%s (%d)**, %s.", f.Title, f.Year, length(f.Runtime))
	if c.PlayURL != "" {
		s += fmt.Sprintf("\n%s/web/#/details?id=%s", strings.TrimRight(c.PlayURL, "/"), item)
	}
	return s
}

func backup(w *store.Week) string {
	if b := w.Backup(); b != nil {
		return fmt.Sprintf("\nBackup from the library: **%s (%d)**, %s.", b.Title, b.Year, length(b.Runtime))
	}
	return ""
}

// TestDownload requests one film and says in Discord when it arrives.
func (c *Cycle) TestDownload(ctx context.Context, f store.Film) error {
	if err := c.Request(ctx, f.TMDB); err != nil {
		return err
	}
	log.Printf("requested %s", f.Title)
	for {
		item, err := c.Find(ctx, f.TMDB)
		if err != nil {
			log.Printf("couldn't check the library: %v", err)
		}
		if item != "" {
			log.Printf("%s has arrived", f.Title)
			_, err := c.Chat.Send(ctx, fmt.Sprintf("bd-%d", f.TMDB), "**Download test.**\n"+c.ready(&f, item), nil)
			return err
		}
		if err := Sleep(ctx, time.Now().Add(time.Minute)); err != nil {
			return err
		}
	}
}
