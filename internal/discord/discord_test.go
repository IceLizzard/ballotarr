package discord

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func client(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New(srv.URL, "secret-token", "77")
	var waits []time.Duration
	c.wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return c, &waits
}

func TestSendPoll(t *testing.T) {
	var body struct {
		Nonce   string `json:"nonce"`
		Enforce bool   `json:"enforce_nonce"`
		Poll    struct {
			Duration int  `json:"duration"`
			Multi    bool `json:"allow_multiselect"`
			Answers  []struct {
				Media media `json:"poll_media"`
			} `json:"answers"`
		} `json:"poll"`
	}
	c, _ := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/channels/77/messages" || r.Header.Get("Authorization") != "Bot secret-token" {
			t.Errorf("unexpected request to %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&body)
		fmt.Fprint(w, `{"id":"1","poll":{"answers":[{"answer_id":4},{"answer_id":9}]}}`)
	})
	m, err := c.SendPoll(context.Background(), "n", "Q", []Answer{{strings.Repeat("é", 80), "🎯"}, {"B", ""}}, 48*time.Hour+time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if m.Poll.Answers[1].ID != 9 {
		t.Errorf("answers = %+v", m.Poll.Answers)
	}
	if body.Poll.Duration != 49 || !body.Poll.Multi || !body.Enforce || body.Nonce != "n" {
		t.Errorf("sent %+v", body)
	}
	if n := utf8.RuneCountInString(body.Poll.Answers[0].Media.Text); n != 55 {
		t.Errorf("long answer has %d characters, want 55", n)
	}
}

func TestRetriesWhenBusyButNotWhenRefused(t *testing.T) {
	calls := 0
	c, waits := client(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls == 1 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		fmt.Fprint(w, `{"id":"1"}`)
	})
	if _, err := c.Me(context.Background()); err != nil || calls != 2 || (*waits)[0] < 3*time.Second {
		t.Errorf("err=%v calls=%d waits=%v", err, calls, *waits)
	}

	calls = 0
	c, _ = client(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"code":50001,"message":"Missing Access"}`)
	})
	_, err := c.Me(context.Background())
	if calls != 1 || err == nil || !strings.Contains(err.Error(), "Missing Access") || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("calls=%d err=%v", calls, err)
	}
}

func TestEndPollAcceptsOneAlreadyEnded(t *testing.T) {
	now := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	expiry := now.Add(-time.Minute)
	c, _ := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"id":"5","poll":{"expiry":%q}}`, expiry.Format(time.RFC3339))
	})
	if err := c.EndPoll(context.Background(), "5", now); err != nil {
		t.Errorf("already ended: %v", err)
	}
	expiry = now.Add(time.Hour)
	if err := c.EndPoll(context.Background(), "5", now); err == nil {
		t.Error("a poll that is still open must not count as ended")
	}
}

func TestVotersReadsEveryPage(t *testing.T) {
	c, _ := client(t, func(w http.ResponseWriter, r *http.Request) {
		n, from := voterPage, 0
		if r.URL.Query().Get("after") == "99" {
			n, from = 3, 100
		}
		var us []User
		for i := range n {
			us = append(us, User{ID: fmt.Sprint(from + i)})
		}
		json.NewEncoder(w).Encode(map[string]any{"users": us})
	})
	if us, err := c.Voters(context.Background(), "1", 2); err != nil || len(us) != 103 {
		t.Errorf("got %d voters, err %v", len(us), err)
	}
}
