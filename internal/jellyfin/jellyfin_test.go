package jellyfin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSize(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.String() != "/Videos/f1/stream?static=true" {
			t.Errorf("sent %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Length", "8686841090")
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := New(srv.URL, "k")
	if n, err := c.Size(context.Background(), "f1"); err != nil || n != 8686841090 {
		t.Errorf("size %d, err %v", n, err)
	}
	status = http.StatusNotFound
	if _, err := c.Size(context.Background(), "f1"); err == nil {
		t.Error("a missing file should be an error")
	}
}

func TestSnapshotReadsEveryAccountAndPagesTheLog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("sent %s, but this client must only read", r.Method)
		}
		if r.Header.Get("Authorization") != `MediaBrowser Token="k"` {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/Users":
			fmt.Fprint(w, `[{"Id":"u1"},{"Id":"u2"}]`)
		case "/Items":
			played := r.URL.Query().Get("userId") == "u2"
			fmt.Fprintf(w, `{"Items":[{"Id":"f1","Name":"Cats","RunTimeTicks":600000000,"ProviderIds":{"Tmdb":"42"},"UserData":{"Played":%t,"ItemId":"f1"}}]}`, played)
		case "/System/ActivityLog/Entries":
			n := logPage
			if r.URL.Query().Get("startIndex") != "0" {
				n = 1
			}
			row := `{"Name":"a","Type":"VideoPlayback","ItemId":"f1","UserId":"u1","Date":"2026-12-13T17:18:02.9109077Z"}`
			fmt.Fprintf(w, `{"Items":[%s]}`, strings.TrimSuffix(strings.Repeat(row+",", n), ","))
		}
	}))
	defer srv.Close()

	s, err := New(srv.URL+"/", "k").Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Films) != 1 || s.Films[0].TMDB() != 42 || s.Films[0].Minutes() != 1 {
		t.Errorf("films = %+v", s.Films)
	}
	if len(s.UserData) != 1 || s.UserData[0].UserID != "u2" || !s.UserData[0].Played {
		t.Errorf("user data = %+v", s.UserData)
	}
	if len(s.Log) != logPage+1 {
		t.Errorf("got %d log entries, want %d", len(s.Log), logPage+1)
	}
	if _, err := New(srv.URL, "wrong").Snapshot(context.Background()); err == nil || strings.Contains(err.Error(), "wrong") {
		t.Errorf("a bad key should fail without showing the key, got %v", err)
	}
}
