// Package jellyfin reads the film library and every account's plays.
// It only ever sends GET and HEAD requests, so it can't change anything.
package jellyfin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Film struct {
	ID           string            `json:"Id"`
	Name         string            `json:"Name"`
	RunTimeTicks int64             `json:"RunTimeTicks"`
	ProviderIDs  map[string]string `json:"ProviderIds"`
}

// TMDB returns the film's TMDB ID, or 0 when Jellyfin hasn't matched it.
func (f Film) TMDB() int {
	for k, v := range f.ProviderIDs {
		if strings.EqualFold(k, "tmdb") {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

func (f Film) Minutes() float64 { return float64(f.RunTimeTicks) / 600_000_000 }

type UserData struct {
	UserID         string    `json:"UserId"`
	ItemID         string    `json:"ItemId"`
	Played         bool      `json:"Played"`
	LastPlayedDate time.Time `json:"LastPlayedDate"`
}

type LogEntry struct {
	Name   string    `json:"Name"`
	Type   string    `json:"Type"`
	ItemID string    `json:"ItemId"`
	UserID string    `json:"UserId"`
	Date   time.Time `json:"Date"`
}

// Snapshot is everything the picker needs from Jellyfin.
type Snapshot struct {
	Films    []Film
	UserData []UserData
	Log      []LogEntry
}

// LoadSnapshot reads a snapshot saved as JSON, for working without a server.
func LoadSnapshot(path string) (*Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Snapshot
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("read snapshot %s: %w", path, err)
	}
	return &s, nil
}

type Client struct {
	base, key string
	http      *http.Client
}

func New(base, key string) *Client {
	return &Client{strings.TrimRight(base, "/"), key, &http.Client{Timeout: 60 * time.Second}}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+c.key+`"`)
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("jellyfin %s: %w", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("jellyfin %s: %s", path, res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return fmt.Errorf("jellyfin %s: %w", path, err)
	}
	return nil
}

// Find returns the library item for a film, or "" if it hasn't arrived.
func (c *Client) Find(ctx context.Context, tmdb int) (string, error) {
	var page struct{ Items []Film }
	q := url.Values{
		"recursive": {"true"}, "includeItemTypes": {"Movie"}, "fields": {"ProviderIds"},
		"enableImages": {"false"}, "collapseBoxSetItems": {"false"},
	}
	if err := c.get(ctx, "/Items", q, &page); err != nil {
		return "", err
	}
	for _, f := range page.Items {
		if f.TMDB() == tmdb {
			return f.ID, nil
		}
	}
	return "", nil
}

// Size returns how big a film's file is right now, in bytes. Jellyfin's own
// record is no use here, because it keeps the size from when it first looked.
func (c *Client) Size(ctx context.Context, item string) (int64, error) {
	path := "/Videos/" + url.PathEscape(item) + "/stream"
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.base+path+"?static=true", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", `MediaBrowser Token="`+c.key+`"`)
	res, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("jellyfin %s: %w", path, err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength < 0 {
		return 0, fmt.Errorf("jellyfin %s: %s with no file size", path, res.Status)
	}
	return res.ContentLength, nil
}

const logPage = 1000

// Snapshot fetches the library, each account's watched state and the activity log.
func (c *Client) Snapshot(ctx context.Context) (*Snapshot, error) {
	var users []struct {
		ID string `json:"Id"`
	}
	if err := c.get(ctx, "/Users", nil, &users); err != nil {
		return nil, err
	}
	s := &Snapshot{}
	seen := map[string]bool{}
	for _, u := range users {
		var page struct {
			Items []struct {
				Film
				UserData *UserData `json:"UserData"`
			}
		}
		q := url.Values{
			"userId": {u.ID}, "recursive": {"true"}, "includeItemTypes": {"Movie"},
			"fields": {"ProviderIds"}, "enableUserData": {"true"}, "enableImages": {"false"},
			// Without this, films in a box set come back as the box set.
			"collapseBoxSetItems": {"false"},
		}
		if err := c.get(ctx, "/Items", q, &page); err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if !seen[it.ID] {
				seen[it.ID] = true
				s.Films = append(s.Films, it.Film)
			}
			if d := it.UserData; d != nil && (d.Played || !d.LastPlayedDate.IsZero()) {
				d.UserID, d.ItemID = u.ID, it.ID
				s.UserData = append(s.UserData, *d)
			}
		}
	}
	for start := 0; ; start += logPage {
		var page struct{ Items []LogEntry }
		q := url.Values{"startIndex": {strconv.Itoa(start)}, "limit": {strconv.Itoa(logPage)}, "hasUserId": {"true"}}
		if err := c.get(ctx, "/System/ActivityLog/Entries", q, &page); err != nil {
			return nil, err
		}
		for _, e := range page.Items {
			if strings.HasPrefix(e.Type, "VideoPlayback") {
				s.Log = append(s.Log, e)
			}
		}
		if len(page.Items) < logPage {
			return s, nil
		}
	}
}
