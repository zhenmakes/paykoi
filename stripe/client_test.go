// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package stripe

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	sdk "github.com/stripe/stripe-go/v87"
	"github.com/zhenmakes/paykoi"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Use an in-process transport with a fresh synthetic key. Never delegate
// to the default transport or contact a Stripe service.
func testClient(t *testing.T, handler transportFunc) *Client {
	t.Helper()
	return clientForMode(t, false, handler)
}

func clientForMode(t *testing.T, live bool, handler transportFunc) *Client {
	t.Helper()
	env := "test"
	if live {
		env = "live"
	}
	cfg := Config{APIKey: "rk_" + env + "_" + rand.Text(), Live: live, WebhookSecret: "whsec_" + rand.Text()}
	c, err := newClient(cfg, transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer r.Body.Close()
		}
		if r.URL.Scheme != "https" || r.URL.Host != "api.stripe.com" ||
			r.Header.Get("Authorization") != "Bearer "+cfg.APIKey ||
			r.Header.Get("Stripe-Version") != sdk.APIVersion || r.Header.Get("Stripe-Account") != "" ||
			r.Header.Get("X-Stripe-Client-Telemetry") != "" {
			t.Fatal("unexpected endpoint, credentials or SDK headers")
		}
		if handler == nil {
			t.Fatal("invalid request reached transport")
		}
		return handler(r)
	}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func reply(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)),
		Header: http.Header{"Content-Type": {"application/json"}},
	}
}

func TestConfig(t *testing.T) {
	for _, prefix := range []string{"rk_test_", "sk_test_"} {
		cfg := Config{APIKey: prefix + rand.Text(), WebhookSecret: "whsec_" + rand.Text()}
		c, err := New(cfg)
		if err != nil || c.webhookSecret != cfg.WebhookSecret {
			t.Fatal("valid test config rejected")
		}
		for _, value := range []any{cfg, &cfg, *c, c} {
			raw, err := json.Marshal(value)
			text := fmt.Sprintf("%v %+v %#v %s", value, value, value, raw)
			if err != nil || strings.Contains(text, cfg.APIKey) || strings.Contains(text, cfg.WebhookSecret) {
				t.Fatal("credential exposed")
			}
		}
	}
	for _, cfg := range []Config{
		{}, {APIKey: "sk_test_"}, {APIKey: "pk_test_" + rand.Text()},
		{APIKey: "sk_" + "live_" + rand.Text()}, {APIKey: "rk_" + "live_" + rand.Text()},
		{Live: true, APIKey: "rk_test_" + rand.Text()}, {Live: true, APIKey: "sk_test_" + rand.Text()},
		{Live: true, APIKey: "pk_" + "live_" + rand.Text()},
		{APIKey: "rk_test_" + rand.Text() + "\n"}, {APIKey: "sk_test_" + rand.Text(), WebhookSecret: "invalid"},
	} {
		c, err := New(cfg)
		if c != nil || !errors.Is(err, paykoi.ErrInvalidRequest) ||
			(cfg.APIKey != "" && strings.Contains(err.Error(), cfg.APIKey)) {
			t.Fatal("unsafe config handling")
		}
	}
}

func TestAPIErrorRedactionAndNoRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"transport", paykoi.ErrInvalidResponse},
		{"timeout", context.DeadlineExceeded},
		{"rate limit", paykoi.ErrInvalidResponse},
		{"server error", paykoi.ErrInvalidResponse},
		{"redirect", paykoi.ErrInvalidResponse},
		{"oversized", paykoi.ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			c := testClient(t, func(r *http.Request) (*http.Response, error) {
				calls++
				switch tc.name {
				case "transport":
					return nil, fmt.Errorf("private transport data %s", r.Header.Get("Authorization"))
				case "timeout":
					return nil, fmt.Errorf("private data: %w", context.DeadlineExceeded)
				case "oversized":
					return reply(sessionBody(orderRequest()) + strings.Repeat(" ", maxResponse)), nil
				case "redirect":
					res := reply(sessionBody(orderRequest()))
					res.StatusCode = http.StatusTemporaryRedirect
					res.Header.Set("Location", "https://third-party.example.test/private")
					return res, nil
				}
				res := reply(`{"error":{"message":"private data","type":"api_error"}}`)
				res.StatusCode = http.StatusInternalServerError
				if tc.name == "rate limit" {
					res.StatusCode = http.StatusTooManyRequests
				}
				res.Header.Set("Stripe-Should-Retry", "true")
				return res, nil
			})
			out, err := c.Start(t.Context(), orderRequest())
			if err != tc.want || out.Next != nil || calls != 1 {
				t.Fatal("expected a single call and a sanitized error")
			}
		})
	}
}

func TestCanceledContext(t *testing.T) {
	c := testClient(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Start(ctx, orderRequest()); !errors.Is(err, context.Canceled) {
		t.Fatal("expected canceled checkout")
	}
	if p, err := c.LookupSession(ctx, sessionID); !errors.Is(err, context.Canceled) || p.State != paykoi.PaymentUnknown {
		t.Fatal("expected canceled lookup")
	}
}
