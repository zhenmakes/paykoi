// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Package epusdt supports CNY orders paid in USDT on TRON through GMPay.
package epusdt

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

// Config selects one trusted EPUSDT installation and merchant credential.
type Config struct {
	BaseURL   string            `json:"-"` // Origin only, e.g. https://pay.example.com.
	PID       string            `json:"-"`
	SecretKey string            `json:"-"`
	Transport http.RoundTripper `json:"-"` // Optional. Defaults to http.DefaultTransport.
}

func (Config) String() string     { return "epusdt.Config{redacted}" }
func (c Config) GoString() string { return c.String() }

type Client struct {
	baseURL, pid, secret string
	http                 *http.Client
}

func (Client) String() string     { return "epusdt.Client{redacted}" }
func (c Client) GoString() string { return c.String() }

var (
	pidPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	secretPattern = regexp.MustCompile(`^[!-~]{1,512}$`)
)

func validURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || !utf8.ValidString(raw) ||
		strings.ContainsAny(raw, " #\\") || len(raw) > 2048 {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" &&
		(u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

// New constructs a client without contacting the gateway.
func New(cfg Config) (*Client, error) {
	base := strings.TrimSuffix(cfg.BaseURL, "/")
	u, err := url.Parse(base)
	if err != nil || !validURL(base) || u.Path != "" || u.RawQuery != "" || u.ForceQuery ||
		!pidPattern.MatchString(cfg.PID) || !secretPattern.MatchString(cfg.SecretKey) {
		return nil, paykoi.ErrInvalidRequest
	}
	return &Client{
		baseURL: base, pid: cfg.PID, secret: cfg.SecretKey,
		http: &http.Client{
			Transport: cfg.Transport, Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// GMPay signs unescaped values. All numbers here are canonical JSON decimals.
func (c *Client) signature(fields map[string]any) string {
	var pairs []string
	for k, v := range fields {
		if k != "signature" && v != nil && v != "" {
			pairs = append(pairs, k+"="+fmt.Sprint(v))
		}
	}
	sort.Strings(pairs)
	mac := hmac.New(sha256.New, []byte(c.secret))
	mac.Write([]byte(strings.Join(pairs, "&")))
	return hex.EncodeToString(mac.Sum(nil))
}

const maxBody = 64 << 10

// Only expose numeric error codes. Responses and transport errors can contain
// signed values, redirect targets, or private gateway diagnostics.
func (c *Client) request(ctx context.Context, path string, params map[string]any) (map[string]any, error) {
	method := http.MethodGet
	var body io.Reader
	if params != nil {
		method = http.MethodPost
		params["signature"] = c.signature(params)
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, paykoi.ErrInvalidRequest
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return nil, paykoi.ErrInvalidRequest
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, paykoi.ErrInvalidResponse
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	var reply struct {
		Code int             `json:"status_code"`
		Data json.RawMessage `json:"data"`
	}
	if err != nil || len(raw) > maxBody || json.Unmarshal(raw, &reply) != nil {
		return nil, paykoi.ErrInvalidResponse
	}
	if res.StatusCode != http.StatusOK || reply.Code != 200 {
		return nil, fmt.Errorf("%w: EPUSDT HTTP %d, status_code %d", paykoi.ErrInvalidResponse, res.StatusCode, reply.Code)
	}
	return decodeFields(reply.Data)
}

// Both data and callbacks are flat objects. Preserve number text and reject
// ambiguous keys before checking signatures or interpreting payment fields.
func decodeFields(raw []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if token, err := d.Token(); err != nil || token != json.Delim('{') || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, paykoi.ErrInvalidResponse
	}
	fields := make(map[string]any)
	for d.More() {
		name, err := d.Token()
		key, ok := name.(string)
		if err != nil || !ok || fields[key] != nil || strings.ToLower(key) != key {
			return nil, paykoi.ErrInvalidResponse
		}
		value, err := d.Token()
		if err != nil {
			return nil, paykoi.ErrInvalidResponse
		}
		switch value.(type) {
		case string, json.Number:
			fields[key] = value
		default:
			return nil, paykoi.ErrInvalidResponse
		}
	}
	return fields, nil
}
