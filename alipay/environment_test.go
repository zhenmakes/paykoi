// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

// Assert destinations independently of the SDK constants. This transport
// handles every request in-process, including those addressed to production.
type environmentRoute struct {
	options   Options
	env       Environment
	proto     Protocol
	api, auth string
}

func environmentRoutes() []environmentRoute {
	const (
		testAPI  = "https://openapi-sandbox.dl.alipaydev.com"
		testAuth = "https://openauth.alipaydev.com/oauth2/appToAppAuth.htm"
		liveAPI  = "https://openapi.alipay.com"
		liveAuth = "https://openauth.alipay.com/oauth2/appToAppAuth.htm"
	)
	return []environmentRoute{
		{Options{}, Sandbox, V2, testAPI, testAuth},
		{Options{Environment: Sandbox, Protocol: V3}, Sandbox, V3, testAPI, testAuth},
		{Options{Environment: Production}, Production, V2, liveAPI, liveAuth},
		{Options{Environment: Production, Protocol: V3}, Production, V3, liveAPI, liveAuth},
	}
}

func (route environmentRoute) intercept(t *testing.T, c *Client, provider *rsa.PrivateKey, steps ...operationStep) {
	t.Helper()
	t.Cleanup(func() {
		if len(steps) != 0 {
			t.Errorf("%d expected requests missing", len(steps))
		}
	})
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if len(steps) == 0 {
			t.Fatal("unexpected outbound request")
		}
		step := steps[0]
		steps = steps[1:]
		if route.proto == V2 {
			if r.Method != http.MethodPost || r.URL.String() != route.api+"/gateway.do" ||
				r.ParseForm() != nil || r.PostForm.Get("method") != step.method {
				t.Fatalf("wrong V2 destination for %s", step.method)
			}
			raw := `{"code":"10000",` + step.response + `}`
			key := strings.ReplaceAll(step.method, ".", "_") + "_response"
			body := `{"` + key + `":` + raw + `,"sign":"` + signText(t, provider, raw) + `"}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		method, target := http.MethodPost, route.api+"/v3/"+strings.ReplaceAll(step.method, ".", "/")
		if step.method == grantQueryMethod {
			method = http.MethodGet
			target += "?app_auth_token=auth%2BA%2F1%3D"
		}
		if r.Method != method || r.URL.String() != target {
			t.Fatalf("wrong V3 destination for %s", step.method)
		}
		return v3Response(t, provider, http.StatusOK, "{"+step.response+"}"), nil
	})
}

const environmentTrade = tradeFields + `,"trade_status":"TRADE_SUCCESS","total_amount":"1.00"`

func TestEnvironmentRoutes(t *testing.T) {
	app, provider := newKey(t), newKey(t)
	cfg := testConfig(app, provider)
	req := paykoi.StartRequest{Order: paykoi.CreateRequest{
		OrderID: "A_123", Subject: "Tea", Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 100},
	}}
	for _, route := range environmentRoutes() {
		t.Run(string(route.env)+"/"+string(route.proto), func(t *testing.T) {
			c, err := NewWithOptions(cfg, route.options)
			if err != nil {
				t.Fatal(err)
			}
			route.intercept(t, c, provider, operationStep{method: "alipay.trade.query", response: environmentTrade})
			want := paykoi.AccountRef{Provider: "alipay", Environment: string(route.env), AppID: "12345", MerchantID: "67890"}
			ctx := t.Context()
			p, err := c.Lookup(ctx, paykoi.PaymentRef{OrderID: req.Order.OrderID})
			if err != nil || p.Account != want || p.State != paykoi.PaymentPaid {
				t.Fatalf("wrong payment account: %+v, %v", p.Account, err)
			}
			if event := verifyOne(t, c, signedNotice(t, provider, nil)); event.Account != want {
				t.Error("notification lost its environment")
			}
			page, err := c.Start(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			wap, err := c.StartWAP(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			for _, session := range []paykoi.CheckoutSession{page, wap} {
				redirect, ok := session.Next.(paykoi.Redirect)
				if !ok || session.Account != want || !strings.HasPrefix(redirect.URL, route.api+"/gateway.do?") {
					t.Error("web checkout used an unrelated gateway or account")
				}
			}
			if sdk, err := c.StartApp(ctx, req); err != nil || sdk.Account != want {
				t.Errorf("app checkout lost its environment: %v", err)
			}
			if old, err := c.Create(ctx, req.Order); err != nil || !strings.HasPrefix(old.RedirectURL, route.api+"/gateway.do?") {
				t.Errorf("legacy checkout used the wrong gateway: %v", err)
			}
			// No retry or redirect may carry a signed request across environments.
			other := "https://openapi.alipay.com/gateway.do"
			if route.env == Production {
				other = "https://openapi-sandbox.dl.alipaydev.com/gateway.do"
			}
			calls := 0
			c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				calls++
				if calls > 1 {
					t.Fatal("followed a cross-environment redirect")
				}
				return &http.Response{
					StatusCode: http.StatusTemporaryRedirect, Header: http.Header{"Location": {other}}, Body: http.NoBody,
				}, nil
			})
			if _, err := c.Lookup(ctx, paykoi.PaymentRef{OrderID: req.Order.OrderID}); err == nil || calls != 1 {
				t.Fatal("expected a rejected redirect without retry")
			}
		})
	}
}

func TestEnvironmentISV(t *testing.T) {
	app, provider := newKey(t), newKey(t)
	cfg := testConfig(app, provider)
	for _, route := range environmentRoutes() {
		t.Run(string(route.env)+"/"+string(route.proto), func(t *testing.T) {
			s, err := NewISV(ISVConfig{
				AppID: cfg.AppID, PrivateKey: cfg.PrivateKey, AlipayPublicKey: cfg.AlipayPublicKey,
				Environment: route.options.Environment, Protocol: route.options.Protocol,
			})
			if err != nil {
				t.Fatal(err)
			}
			route.intercept(t, s.client, provider,
				operationStep{method: tokenMethod, response: grantResponse},
				operationStep{method: grantQueryMethod, response: grantStatus},
				operationStep{method: grantQueryMethod, response: grantStatus},
				operationStep{method: "alipay.trade.query", response: environmentTrade},
				operationStep{method: tokenMethod, response: grantResponse},
			)
			link, err := s.AuthorizationURL("https://merchant.example/callback", "session")
			if err != nil || !strings.HasPrefix(link, route.auth+"?") {
				t.Fatalf("wrong merchant authorization gateway: %v", err)
			}
			ctx := t.Context()
			g, err := s.Exchange(ctx, "one-time")
			if err != nil || g.Environment != route.env {
				t.Fatalf("exchange lost its environment: %v", err)
			}
			info, err := s.QueryGrant(ctx, g.AppAuthToken)
			if err != nil || info.Environment != route.env {
				t.Fatalf("grant query lost its environment: %v", err)
			}
			if route.env == Sandbox {
				g.Environment = "" // Previously stored grants were sandbox-only.
			}
			merchant, err := s.Merchant(ctx, g)
			if err != nil {
				t.Fatal(err)
			}
			merchant.httpClient.Transport = s.client.httpClient.Transport
			want := paykoi.AccountRef{
				Provider: "alipay", Environment: string(route.env),
				AppID: "12345", MerchantID: "67890", AuthorizedAppID: "23456",
			}
			p, err := merchant.Lookup(ctx, paykoi.PaymentRef{OrderID: "A_123"})
			if err != nil || p.Account != want {
				t.Fatalf("delegated trade lost its account: %+v, %v", p.Account, err)
			}
			next, err := s.Refresh(ctx, g)
			if err != nil || next.Environment != route.env {
				t.Fatalf("refresh lost its environment: %v", err)
			}
			v, err := s.Notifications(want)
			if err != nil {
				t.Fatal(err)
			}
			form := signedNotice(t, provider, map[string]string{"auth_app_id": "23456"})
			batch, err := v.VerifyEvents(ctx, tradeInput(form))
			if err != nil || len(batch.Events) != 1 || batch.Events[0].Account != want {
				t.Fatalf("historical notification lost its environment: %v", err)
			}
			// The transport queue is now empty. Cross-environment credentials
			// must be rejected before even a token validation request is sent.
			for _, other := range []Environment{Sandbox, Production, "", "invalid"} {
				if other == route.env {
					continue
				}
				account := want
				account.Environment = string(other)
				if v, err := s.Notifications(account); v != nil || !errors.Is(err, paykoi.ErrInvalidRequest) {
					t.Errorf("accepted notification account from %q", other)
				}
				if other == "" && route.env == Sandbox {
					continue
				}
				bad := next
				bad.Environment = other
				if m, err := s.Merchant(ctx, bad); m != nil || !errors.Is(err, ErrInvalidGrant) {
					t.Errorf("accepted merchant grant from %q", other)
				}
				if got, err := s.Refresh(ctx, bad); got != (Grant{}) || !errors.Is(err, ErrInvalidGrant) {
					t.Errorf("refreshed grant from %q", other)
				}
			}
		})
	}
}

func TestEnvironmentValidation(t *testing.T) {
	if Sandbox != "sandbox" || Production != "production" {
		t.Fatal("unstable environment names in persisted accounts and grants")
	}
	cfg := testConfig(newKey(t), newKey(t))
	for _, opts := range []Options{
		{Environment: "Production"}, {Environment: "production "}, {Environment: "https://other.example"},
		{Environment: Production, Protocol: "unknown"},
	} {
		if c, err := NewWithOptions(cfg, opts); c != nil || !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("accepted invalid direct options")
		}
		if s, err := NewISV(ISVConfig{
			AppID: cfg.AppID, PrivateKey: cfg.PrivateKey, AlipayPublicKey: cfg.AlipayPublicKey,
			Environment: opts.Environment, Protocol: opts.Protocol,
		}); s != nil || !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("accepted invalid ISV options")
		}
	}
	c, err := New(cfg)
	if err != nil || c.account().Environment != "sandbox" || c.protocol != V2 {
		t.Fatalf("New changed its defaults: %v", err)
	}
	c, err = NewWithProtocol(cfg, V3)
	if err != nil || c.account().Environment != "sandbox" || c.protocol != V3 {
		t.Fatalf("NewWithProtocol changed its environment: %v", err)
	}
}
