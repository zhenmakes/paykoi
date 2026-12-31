// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Package stripe supports one-time payments through Stripe-hosted Checkout
// in test mode by default. Live payments require explicit opt-in.
package stripe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	sdk "github.com/stripe/stripe-go/v87"
	"github.com/zhenmakes/paykoi"
)

// Config accepts a restricted key (preferred) or a secret key for the
// selected environment. WebhookSecret authenticates events from its endpoint.
type Config struct {
	APIKey        string `json:"-"`
	WebhookSecret string `json:"-"`
	Live          bool   `json:"-"` // false selects test mode, including when omitted.
}

func (Config) String() string     { return "stripe.Config{redacted}" }
func (c Config) GoString() string { return c.String() }

type Client struct {
	api           *sdk.Client
	webhookSecret string
	live          bool
}

func (Client) String() string     { return "stripe.Client{redacted}" }
func (c Client) GoString() string { return c.String() }

func (c *Client) account() paykoi.AccountRef {
	env := "test"
	if c != nil && c.live {
		env = "live"
	}
	return paykoi.AccountRef{Provider: "stripe", Environment: env}
}

var (
	apiKeyPattern = regexp.MustCompile(`^[rs]k_(test|live)_[A-Za-z0-9_-]+$`)
	secretPattern = regexp.MustCompile(`^whsec_[A-Za-z0-9_-]+$`)
)

// New constructs a client without sending a request. The caller
// controls retries and must persist the original idempotency key and order.
func New(cfg Config) (*Client, error) {
	return newClient(cfg, http.DefaultTransport)
}

func newClient(cfg Config, transport http.RoundTripper) (*Client, error) {
	if match := apiKeyPattern.FindStringSubmatch(cfg.APIKey); match == nil || (match[1] == "live") != cfg.Live {
		return nil, fmt.Errorf("%w: invalid Stripe API key for this environment", paykoi.ErrInvalidRequest)
	}
	if cfg.WebhookSecret != "" && !secretPattern.MatchString(cfg.WebhookSecret) {
		return nil, fmt.Errorf("%w: invalid Stripe webhook secret", paykoi.ErrInvalidRequest)
	}
	backends := sdk.NewBackendsWithConfig(&sdk.BackendConfig{
		HTTPClient: &http.Client{
			Transport:     boundedTransport{transport},
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		LeveledLogger:     &sdk.LeveledLogger{Level: sdk.LevelNull},
		MaxNetworkRetries: sdk.Int64(0),
		EnableTelemetry:   sdk.Bool(false),
	})
	return &Client{
		api:           sdk.NewClient(cfg.APIKey, sdk.WithBackends(backends)),
		webhookSecret: cfg.WebhookSecret,
		live:          cfg.Live,
	}, nil
}

// stripe-go buffers the response before decoding it. Read one extra byte so
// even a valid JSON prefix of an oversized response is rejected.
const maxResponse = 1 << 20

type boundedTransport struct{ http.RoundTripper }

func (t boundedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := t.RoundTripper.RoundTrip(r)
	if err == nil && res != nil && res.Body != nil {
		res.Body = struct {
			io.Reader
			io.Closer
		}{io.LimitReader(res.Body, maxResponse+1), res.Body}
	}
	return res, err
}

// SDK errors may contain the request URL, credentials, or a raw response.
// A transport failure cannot establish the outcome of a write.
func (c *Client) checkResponse(s *sdk.CheckoutSession, err error) error {
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case err != nil, s == nil, s.LastResponse == nil, s.LastResponse.StatusCode != http.StatusOK,
		len(s.LastResponse.RawJSON) > maxResponse, !c.validPayload(s.LastResponse.RawJSON):
		return paykoi.ErrInvalidResponse
	}
	return nil
}
