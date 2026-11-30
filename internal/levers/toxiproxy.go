package levers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// toxiClient is a tiny client for the toxiproxy admin HTTP API.
// See phase0 #4: admin port 8474, proxies at POST /proxies, toxics at
// POST /proxies/<name>/toxics.
type toxiClient struct {
	base string // e.g. http://host:8474
	hc   *http.Client
}

func newToxiClient(base string) *toxiClient {
	return &toxiClient{base: strings.TrimRight(base, "/"), hc: &http.Client{Timeout: 5 * time.Second}}
}

type toxicProxy struct {
	Name     string `json:"name"`
	Listen   string `json:"listen"`
	Upstream string `json:"upstream"`
	Enabled  bool   `json:"enabled"`
}

// ensureProxy creates or updates a named proxy. Returns the resulting proxy.
func (c *toxiClient) ensureProxy(ctx context.Context, p toxicProxy) error {
	// Try create; if it 409s, update.
	if err := c.do(ctx, http.MethodPost, "/proxies", p, nil); err == nil {
		return nil
	}
	// Update with POST /proxies/<name>.
	return c.do(ctx, http.MethodPost, "/proxies/"+url.PathEscape(p.Name), p, nil)
}

// deleteProxy removes a proxy if it exists.
func (c *toxiClient) deleteProxy(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/proxies/"+url.PathEscape(name), nil, nil)
}

// setEnabled turns a proxy on or off. SPEC L7 partition.
func (c *toxiClient) setEnabled(ctx context.Context, name string, enabled bool) error {
	payload := map[string]any{"enabled": enabled}
	return c.do(ctx, http.MethodPost, "/proxies/"+url.PathEscape(name), payload, nil)
}

type toxic struct {
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Stream     string         `json:"stream,omitempty"`
	Toxicity   float64        `json:"toxicity,omitempty"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// addToxic adds a toxic to a proxy. If a toxic with the same name exists, it is
// removed first (POST /proxies/<p>/toxics does not accept duplicates).
func (c *toxiClient) addToxic(ctx context.Context, proxy string, t toxic) error {
	_ = c.do(ctx, http.MethodDelete, fmt.Sprintf("/proxies/%s/toxics/%s", url.PathEscape(proxy), url.PathEscape(t.Name)), nil, nil)
	return c.do(ctx, http.MethodPost, "/proxies/"+url.PathEscape(proxy)+"/toxics", t, nil)
}

func (c *toxiClient) removeToxic(ctx context.Context, proxy, name string) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/proxies/%s/toxics/%s", url.PathEscape(proxy), url.PathEscape(name)), nil, nil)
}

// do performs an HTTP request with optional JSON body and optional JSON out.
func (c *toxiClient) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("toxiproxy %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
