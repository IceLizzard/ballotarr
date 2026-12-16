package seerr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequest(t *testing.T) {
	tests := []struct {
		name, media string
		reply       int
		posts       int
		wantErr     bool
	}{
		{"new film", `null`, http.StatusCreated, 1, false},
		{"already requested", `{"status":3}`, http.StatusCreated, 0, false},
		{"deleted film can be requested again", `{"status":7}`, http.StatusCreated, 1, false},
		{"refused", `null`, http.StatusForbidden, 1, true},
		{"server error is not repeated", `null`, http.StatusInternalServerError, 1, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			posts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					fmt.Fprintf(w, `{"id":98,"mediaInfo":%s}`, tt.media)
					return
				}
				posts++
				var b struct {
					MediaType string
					MediaID   int
				}
				json.NewDecoder(r.Body).Decode(&b)
				if r.URL.Path != "/api/v1/request" || b.MediaType != "movie" || b.MediaID != 98 {
					t.Errorf("posted %+v to %s", b, r.URL.Path)
				}
				w.WriteHeader(tt.reply)
			}))
			defer srv.Close()
			err := New(srv.URL, "k").Request(context.Background(), 98)
			if posts != tt.posts || (err != nil) != tt.wantErr {
				t.Errorf("posts=%d err=%v", posts, err)
			}
		})
	}
}
