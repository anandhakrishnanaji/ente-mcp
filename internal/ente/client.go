// Package ente is a minimal read-only Ente Photos client, ported from
// github.com/ente-io/ente cli/ @ e84bd5f5 (AGPL-3.0). See docs/step0-cli-summary.md.
package ente

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	HostedAPI = "https://api.ente.com"         // cli/utils/constants/constants.go
	clientPkg = "io.ente.photos"               // cli/internal/api/enums.go
	filesHost = "https://files.ente.com/"      // cli/internal/api/files.go:13
	thumbHost = "https://thumbnails.ente.com/" // web/packages/gallery/services/download.ts:137
)

type Client struct {
	base  string
	token string       // base64url(token), as cli/pkg/sync.go:85
	http  *http.Client // API calls (bounded)
	dl    *http.Client // content downloads (bounded by ctx only: large videos)
	retry time.Duration
}

func New(base string) *Client {
	if base == "" {
		base = HostedAPI
	}
	return &Client{
		base:  strings.TrimRight(base, "/"),
		http:  &http.Client{Timeout: 2 * time.Minute, CheckRedirect: dropTokenOffHost},
		dl:    &http.Client{CheckRedirect: dropTokenOffHost},
		retry: 5 * time.Second,
	}
}

// dropTokenOffHost stops the auth token following a redirect to another host
// (Go forwards custom headers on redirect).
func dropTokenOffHost(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("too many redirects")
	}
	if req.URL.Host != via[0].URL.Host {
		req.Header.Del("X-Auth-Token")
	}
	return nil
}

func (c *Client) API() string { return c.base }

type APIError struct {
	Status int
	Body   string
}

func (e *APIError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.Status, e.Body) }

func isStatus(err error, code int) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == code
}

// call does a JSON request against museum. body and out may be nil.
func (c *Client) call(ctx context.Context, method, path string, q url.Values, body, out any) error {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("X-Client-Package", clientPkg)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("X-Auth-Token", c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, stripURL(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return &APIError{Status: resp.StatusCode, Body: truncate(string(data), 300)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// Ping checks museum's /ping.
func (c *Client) Ping(ctx context.Context) error {
	return c.call(ctx, "GET", "/ping", nil, nil, nil)
}

// openContent returns a reader over the ENCRYPTED bytes of a file body
// (kind "file") or thumbnail (kind "thumbnail"). Ported paths:
//   - hosted Ente: files.ente.com / thumbnails.ente.com proxies with the token
//     header (cli/internal/api/files.go:46, web/.../gallery/services/download.ts:130-145)
//   - self-hosted: /files/{download,thumbnail}/v3/{id} → presigned URL; on 404,
//     the legacy /files/{download,preview}/{id}?token= (web/packages/base/file-download.ts:44-58)
func (c *Client) openContent(ctx context.Context, kind string, id int64) (io.ReadCloser, error) {
	if c.base == HostedAPI {
		host := filesHost
		if kind == "thumbnail" {
			host = thumbHost
		}
		return c.get(ctx, fmt.Sprintf("%s?fileID=%d", host, id), true)
	}
	v3, legacy := "download", "download"
	if kind == "thumbnail" {
		v3, legacy = "thumbnail", "preview"
	}
	var res struct {
		URL string `json:"url"`
	}
	err := c.call(ctx, "GET", fmt.Sprintf("/files/%s/v3/%d", v3, id), nil, nil, &res)
	if isStatus(err, http.StatusNotFound) { // museum older than the v3 endpoints
		q := url.Values{"token": {c.token}}
		return c.get(ctx, fmt.Sprintf("%s/files/%s/%d?%s", c.base, legacy, id, q.Encode()), false)
	}
	if err != nil {
		return nil, err
	}
	return c.get(ctx, res.URL, false)
}

// get fetches content with the CLI download client's retry policy (3 retries
// on 429/5xx, cli/internal/api/client.go:73). URLs never appear in errors.
func (c *Client) get(ctx context.Context, u string, auth bool) (io.ReadCloser, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, errors.New("bad content url")
		}
		req.Header.Set("X-Client-Package", clientPkg)
		if auth {
			req.Header.Set("X-Auth-Token", c.token)
		}
		resp, err := c.dl.Do(req)
		if err != nil {
			return nil, fmt.Errorf("content GET: %w", stripURL(err))
		}
		if resp.StatusCode < 400 {
			return resp.Body, nil
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		resp.Body.Close()
		if (resp.StatusCode == 429 || resp.StatusCode >= 500) && attempt < 3 {
			select {
			case <-time.After(c.retry * time.Duration(attempt+1)):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, &APIError{Status: resp.StatusCode, Body: string(b)}
	}
}

// contentToFile streams content to path (created with mode 600, never overwritten).
func (c *Client) contentToFile(ctx context.Context, kind string, id int64, path string) error {
	body, err := c.openContent(ctx, kind, id)
	if err != nil {
		return err
	}
	defer body.Close()
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, body); err != nil {
		out.Close()
		return fmt.Errorf("content GET: %w", stripURL(err))
	}
	return out.Close()
}

// stripURL drops the URL from net/http errors (presigned URLs carry signatures,
// legacy URLs carry the token).
func stripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}
