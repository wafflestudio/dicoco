// Package cloudkv stores small values in a Cloudflare Workers KV namespace.
package cloudkv

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

type Client struct {
	base, token string
	http        *http.Client
}

func New(accountID, namespaceID, token string) *Client {
	return &Client{
		base:  "https://api.cloudflare.com/client/v4/accounts/" + url.PathEscape(accountID) + "/storage/kv/namespaces/" + url.PathEscape(namespaceID) + "/values/",
		token: token,
		http:  &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, key string, value []byte) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+url.PathEscape(key), bytes.NewReader(value))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if value != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Cloudflare KV %s: %w", method, err)
	}
	return resp, nil
}

// Get returns nil without an error when the key does not exist.
func (c *Client) Get(ctx context.Context, key string) ([]byte, error) {
	resp, err := c.do(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// An unknown namespace (code 10013) is also a 404 and must not read as
		// an empty store.
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if bytes.Contains(body, []byte("10013")) {
			return nil, fmt.Errorf("Cloudflare KV GET: namespace not found")
		}
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Cloudflare KV GET: HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 1<<20))
}

func (c *Client) Put(ctx context.Context, key string, value []byte) error {
	resp, err := c.do(ctx, http.MethodPut, key, value)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Cloudflare KV PUT: HTTP %d", resp.StatusCode)
	}
	return nil
}
