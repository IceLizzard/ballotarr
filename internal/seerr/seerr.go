// Package seerr looks films up through Seerr, which fronts TMDB.
// Request is the only call that changes anything.
package seerr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Named is an ID and its label, such as a genre.
type Named struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Film holds the fields shared by lists and full details.
type Film struct {
	ID        int     `json:"id"`
	MediaType string  `json:"mediaType"`
	Title     string  `json:"title"`
	Overview  string  `json:"overview"`
	Language  string  `json:"originalLanguage"`
	Released  string  `json:"releaseDate"`
	Rating    float64 `json:"voteAverage"`
	Votes     int     `json:"voteCount"`
	Poster    string  `json:"posterPath"`
	GenreIDs  []int   `json:"genreIds"`
	MediaInfo *struct {
		Status int `json:"status"`
	} `json:"mediaInfo"`
}

func (f Film) Year() int {
	if len(f.Released) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(f.Released[:4])
	return y
}

// Tracked means Seerr already has the film requested or available.
func (f Film) Tracked() bool {
	return f.MediaInfo != nil && f.MediaInfo.Status >= 2 && f.MediaInfo.Status <= 5
}

// Details adds what only a single-film lookup returns.
type Details struct {
	Film
	Runtime    int     `json:"runtime"`
	Genres     []Named `json:"genres"`
	Keywords   []Named `json:"keywords"`
	Collection *Named  `json:"collection"`
	Credits    struct {
		Crew []struct {
			Named
			Job string `json:"job"`
		} `json:"crew"`
	} `json:"credits"`
	Releases struct {
		Results []struct {
			Dates []struct {
				Date time.Time `json:"release_date"`
				Type int       `json:"type"`
			} `json:"release_dates"`
		} `json:"results"`
	} `json:"releases"`
}

func (d *Details) Directors() []int {
	var out []int
	for _, c := range d.Credits.Crew {
		if c.Job == "Director" {
			out = append(out, c.ID)
		}
	}
	return out
}

// HomeReleased reports whether a digital, disc or TV release exists by now.
// Older films often lack those dates, so a year in cinemas also counts.
func (d *Details) HomeReleased(now time.Time) bool {
	for _, r := range d.Releases.Results {
		for _, x := range r.Dates {
			if x.Type >= 4 && x.Type <= 6 && !x.Date.After(now) {
				return true
			}
		}
	}
	t, err := time.Parse("2006-01-02", d.Released)
	return err == nil && t.AddDate(1, 0, 0).Before(now)
}

type Client struct {
	base, key string
	http      *http.Client
	slots     chan struct{}
	mu        sync.Mutex
	cache     map[string][]byte
}

func New(base, key string) *Client {
	return &Client{
		base: strings.TrimRight(base, "/") + "/api/v1", key: key,
		http: &http.Client{Timeout: 30 * time.Second}, slots: make(chan struct{}, 6), cache: map[string][]byte{},
	}
}

func (c *Client) get(ctx context.Context, path string, q map[string]string, out any) error {
	v := make([]string, 0, len(q))
	for k, x := range q {
		// Seerr rejects "+" for a space, which url.Values would produce.
		v = append(v, k+"="+strings.ReplaceAll(url.QueryEscape(x), "+", "%20"))
	}
	// Map order is random, so the cache key needs a fixed order.
	sort.Strings(v)
	u := path
	if len(v) > 0 {
		u += "?" + strings.Join(v, "&")
	}
	c.mu.Lock()
	body, ok := c.cache[u]
	c.mu.Unlock()
	if !ok {
		var err error
		if body, err = c.fetch(ctx, http.MethodGet, u, nil); err != nil {
			return err
		}
		c.mu.Lock()
		c.cache[u] = body
		c.mu.Unlock()
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("seerr %s: %w", path, err)
	}
	return nil
}

// Request asks Seerr to download a film. It does nothing if Seerr already has
// it requested, so calling it again after a lost reply is safe.
func (c *Client) Request(ctx context.Context, id int) error {
	// Skip the cache, which could be days old by the end of a vote.
	body, err := c.fetch(ctx, http.MethodGet, fmt.Sprintf("/movie/%d", id), nil)
	if err != nil {
		return err
	}
	var f Film
	if err := json.Unmarshal(body, &f); err != nil {
		return fmt.Errorf("seerr film %d: %w", id, err)
	}
	if f.Tracked() {
		return nil
	}
	payload, err := json.Marshal(map[string]any{"mediaType": "movie", "mediaId": id})
	if err != nil {
		return err
	}
	_, err = c.fetch(ctx, http.MethodPost, "/request", payload)
	return err
}

func (c *Client) Movie(ctx context.Context, id int) (*Details, error) {
	var d Details
	if err := c.get(ctx, fmt.Sprintf("/movie/%d", id), nil, &d); err != nil {
		return nil, err
	}
	for _, g := range d.Genres {
		d.GenreIDs = append(d.GenreIDs, g.ID)
	}
	return &d, nil
}

func (c *Client) list(ctx context.Context, path string, q map[string]string) ([]Film, error) {
	var p struct{ Results []Film }
	err := c.get(ctx, path, q, &p)
	return p.Results, err
}

func (c *Client) Recommendations(ctx context.Context, id int) ([]Film, error) {
	return c.list(ctx, fmt.Sprintf("/movie/%d/recommendations", id), map[string]string{"page": "1"})
}

func (c *Client) Discover(ctx context.Context, q map[string]string) ([]Film, error) {
	return c.list(ctx, "/discover/movies", q)
}

// FindByTitle finds the best-known film with exactly this title released by then.
func (c *Client) FindByTitle(ctx context.Context, title string, by time.Time) (*Film, error) {
	fs, err := c.list(ctx, "/search", map[string]string{"query": title, "page": "1"})
	if err != nil {
		return nil, err
	}
	var best *Film
	for i, f := range fs {
		if f.MediaType == "movie" && strings.EqualFold(f.Title, title) && f.Released != "" &&
			f.Released <= by.Format("2006-01-02") && (best == nil || f.Votes > best.Votes) {
			best = &fs[i]
		}
	}
	return best, nil
}

// EarlierParts lists the films in a collection released before the given date.
func (c *Client) EarlierParts(ctx context.Context, collection int, released string) ([]int, error) {
	var col struct{ Parts []Film }
	if err := c.get(ctx, fmt.Sprintf("/collection/%d", collection), nil, &col); err != nil {
		return nil, err
	}
	var out []int
	for _, p := range col.Parts {
		if p.Released != "" && p.Released < released {
			out = append(out, p.ID)
		}
	}
	return out, nil
}
