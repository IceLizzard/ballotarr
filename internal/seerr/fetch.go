package seerr

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"
)

const attempts = 3

// fetch limits how many requests run at once and retries brief failures. It
// never repeats a POST, because the first may have worked.
func (c *Client) fetch(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var last error
	for try := range attempts {
		if try > 0 {
			select {
			case <-time.After(time.Duration(try) * time.Second):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Api-Key", c.key)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.http.Do(req)
		if err != nil {
			last = fmt.Errorf("seerr %s: %w", path, err)
			if method != http.MethodGet {
				break
			}
			continue
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err == nil && (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated) {
			return body, nil
		}
		if err == nil {
			err = fmt.Errorf("%s", res.Status)
		}
		last = fmt.Errorf("seerr %s: %w", path, err)
		if method != http.MethodGet || res.StatusCode < 500 && res.StatusCode != http.StatusTooManyRequests {
			break
		}
	}
	return nil, last
}
