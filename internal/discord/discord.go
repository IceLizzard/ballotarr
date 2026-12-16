// Package discord posts polls and reads votes with plain web requests.
// It holds no permanent connection to Discord.
package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	API = "https://discord.com/api/v10"
	// Permissions covers viewing the channel, sending messages, embeds and
	// polls, and reading message history.
	Permissions = 1<<10 | 1<<11 | 1<<14 | 1<<16 | 1<<49

	maxQuestion = 300
	maxAnswer   = 55
	attempts    = 4
	voterPage   = 100
)

type Embed struct {
	Title       string `json:"title"`
	URL         string `json:"url,omitempty"`
	Description string `json:"description,omitempty"`
	Thumbnail   *Image `json:"thumbnail,omitempty"`
}

type Image struct {
	URL string `json:"url"`
}

type User struct {
	ID         string `json:"id"`
	Username   string `json:"username"`
	GlobalName string `json:"global_name"`
}

// Name is what people see in Discord.
func (u User) Name() string {
	if u.GlobalName != "" {
		return u.GlobalName
	}
	return u.Username
}

type media struct {
	Text  string `json:"text"`
	Emoji *emoji `json:"emoji,omitempty"`
}

type emoji struct {
	Name string `json:"name"`
}

type Message struct {
	ID     string `json:"id"`
	Author User   `json:"author"`
	Poll   *struct {
		Question media     `json:"question"`
		Expiry   time.Time `json:"expiry"`
		Answers  []struct {
			ID    int   `json:"answer_id"`
			Media media `json:"poll_media"`
		} `json:"answers"`
	} `json:"poll"`
}

type Answer struct{ Text, Emoji string }

// Error is a refusal from Discord.
type Error struct {
	Status  int
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("discord said %d: %s (code %d)", e.Status, e.Message, e.Code)
}

type Client struct {
	base, token, channel string
	http                 *http.Client
	wait                 func(context.Context, time.Duration) error
}

func New(base, token, channel string) *Client {
	return &Client{base, token, channel, &http.Client{Timeout: 30 * time.Second}, sleep}
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send posts a message. Discord drops a repeat with the same nonce within a
// few minutes, which makes retrying safe.
func (c *Client) Send(ctx context.Context, nonce, text string, embeds []Embed) (*Message, error) {
	return c.create(ctx, nonce, map[string]any{"content": text, "embeds": embeds})
}

// SendPoll posts a poll that takes several answers per person. Discord only
// accepts whole hours, so the caller ends it early if needed.
func (c *Client) SendPoll(ctx context.Context, nonce, question string, answers []Answer, open time.Duration) (*Message, error) {
	var as []map[string]media
	for _, a := range answers {
		m := media{Text: Shorten(a.Text, maxAnswer)}
		if a.Emoji != "" {
			m.Emoji = &emoji{a.Emoji}
		}
		as = append(as, map[string]media{"poll_media": m})
	}
	hours := max(1, int((open+time.Hour-1)/time.Hour))
	m, err := c.create(ctx, nonce, map[string]any{"poll": map[string]any{
		"question": media{Text: Shorten(question, maxQuestion)}, "answers": as,
		"duration": hours, "allow_multiselect": true, "layout_type": 1,
	}})
	if err == nil && (m.Poll == nil || len(m.Poll.Answers) != len(answers)) {
		err = errors.New("discord accepted the message but returned no usable poll")
	}
	return m, err
}

func (c *Client) create(ctx context.Context, nonce string, body map[string]any) (*Message, error) {
	body["nonce"], body["enforce_nonce"] = nonce, true
	body["allowed_mentions"] = map[string]any{"parse": []string{}}
	var m Message
	return &m, c.do(ctx, http.MethodPost, "/messages", body, &m)
}

// FindPoll looks through recent messages for this bot's poll with a question.
func (c *Client) FindPoll(ctx context.Context, question string) (*Message, error) {
	me, err := c.Me(ctx)
	if err != nil {
		return nil, err
	}
	var ms []Message
	if err := c.do(ctx, http.MethodGet, "/messages?limit=50", nil, &ms); err != nil {
		return nil, err
	}
	for i, m := range ms {
		if m.Author.ID == me.ID && m.Poll != nil && m.Poll.Question.Text == Shorten(question, maxQuestion) {
			return &ms[i], nil
		}
	}
	return nil, nil
}

// Me returns the bot's own account, which also proves the token works.
func (c *Client) Me(ctx context.Context) (*User, error) {
	var u User
	return &u, c.call(ctx, http.MethodGet, "/users/@me", nil, &u)
}

// EndPoll closes a poll. Closing one that has already ended is fine.
func (c *Client) EndPoll(ctx context.Context, message string, now time.Time) error {
	err := c.do(ctx, http.MethodPost, "/polls/"+message+"/expire", nil, nil)
	if err == nil {
		return nil
	}
	var m Message
	if c.do(ctx, http.MethodGet, "/messages/"+message, nil, &m) == nil && m.Poll != nil && !m.Poll.Expiry.After(now) {
		return nil
	}
	return err
}

// Voters lists everyone who picked an answer.
func (c *Client) Voters(ctx context.Context, message string, answer int) ([]User, error) {
	var all []User
	after := ""
	for {
		q := url.Values{"limit": {strconv.Itoa(voterPage)}}
		if after != "" {
			q.Set("after", after)
		}
		var page struct{ Users []User }
		path := fmt.Sprintf("/polls/%s/answers/%d?%s", message, answer, q.Encode())
		if err := c.do(ctx, http.MethodGet, path, nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Users...)
		if len(page.Users) < voterPage {
			return all, nil
		}
		after = page.Users[len(page.Users)-1].ID
	}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	return c.call(ctx, method, "/channels/"+c.channel+path, in, out)
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}
	var last error
	for try := range attempts {
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bot "+c.token)
		req.Header.Set("User-Agent", "DiscordBot (ballotarr, 0.1)")
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		delay := time.Duration(try+1) * 2 * time.Second
		res, err := c.http.Do(req)
		if err != nil {
			last = err
		} else {
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			switch {
			case err != nil:
				last = err
			case res.StatusCode < 300:
				if out == nil {
					return nil
				}
				return json.Unmarshal(body, out)
			default:
				e := &Error{Status: res.StatusCode}
				if json.Unmarshal(body, e) != nil || e.Message == "" {
					e.Message = http.StatusText(res.StatusCode)
				}
				if res.StatusCode != http.StatusTooManyRequests && res.StatusCode < 500 {
					return e
				}
				if s, err := strconv.ParseFloat(res.Header.Get("Retry-After"), 64); err == nil {
					delay = time.Duration(s*float64(time.Second)) + 100*time.Millisecond
				}
				last = e
			}
		}
		if try < attempts-1 {
			if err := c.wait(ctx, delay); err != nil {
				return err
			}
		}
	}
	return last
}

// Shorten trims text to n characters, marking the cut.
func Shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
