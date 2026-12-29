// Package komga lists Komga libraries and asks Komga to scan one of them.
package komga

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// Library is one entry from GET /api/v1/libraries. Root is only reported to
// admin users, the same role a scan request needs.
type Library struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Root string `json:"root"`
}

// Client authenticates with a Komga API key.
type Client struct {
	base, apiKey string
	http         *http.Client
}

func New(base, apiKey string) *Client {
	return &Client{base: base, apiKey: apiKey, http: &http.Client{
		Timeout: 30 * time.Second,
		// Never forward the key to another host or accept a login page as success.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) do(ctx context.Context, method, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, nil)
	if err != nil {
		return fmt.Errorf("komga request: %w", err)
	}
	req.Header.Set("X-API-Key", c.apiKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("komga request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("komga status %d", resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("komga decode: %w", err)
	}
	return nil
}

// ListLibraries returns the libraries visible to the API key's user.
func (c *Client) ListLibraries(ctx context.Context) ([]Library, error) {
	var libs []Library
	err := c.do(ctx, http.MethodGet, "/api/v1/libraries", &libs)
	return libs, err
}

// Ping verifies the URL and API key without starting any library work.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.ListLibraries(ctx)
	return err
}

// ScanLibrary queues a normal (not deep) scan of one library.
func (c *Client) ScanLibrary(id string) error {
	return c.do(context.Background(), http.MethodPost, "/api/v1/libraries/"+url.PathEscape(id)+"/scan", nil)
}
