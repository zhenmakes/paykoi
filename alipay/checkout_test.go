// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func TestStartProducts(t *testing.T) {
	v2, app, provider := testClient(t)
	v3, err := NewWithProtocol(testConfig(app, provider), V3)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Client{v2, v3} {
		c.httpClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("checkout must sign locally")
			return nil, nil
		})
		for _, tc := range []struct {
			method, product string
			start           func(context.Context, paykoi.StartRequest) (paykoi.CheckoutSession, error)
		}{
			{"alipay.trade.page.pay", "FAST_INSTANT_TRADE_PAY", c.Start},
			{"alipay.trade.wap.pay", "QUICK_WAP_WAY", c.StartWAP},
			{"alipay.trade.app.pay", "QUICK_MSECURITY_PAY", c.StartApp},
		} {
			t.Run(string(c.protocol)+"/"+tc.method, func(t *testing.T) {
				req := paykoi.CreateRequest{
					OrderID: "P_1", Subject: "茶 + 20% 折扣", Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 1},
					NotifyURL: "https://merchant.example/notify?a=1&b=2",
					ExpiresAt: time.Now().Add(5 * time.Minute),
				}
				callbacks := "&notify_url=" + req.NotifyURL
				if tc.method != "alipay.trade.app.pay" {
					req.ReturnURL = "https://merchant.example/done?ref=P_1"
					callbacks += "&return_url=" + req.ReturnURL
				}
				session, err := tc.start(t.Context(), paykoi.StartRequest{Order: req})
				if err != nil {
					t.Fatal(err)
				}
				if session.Account != c.account() || session.Ref != (paykoi.PaymentRef{OrderID: req.OrderID}) ||
					session.SessionID != "" || session.ExpiresAt == nil || *session.ExpiresAt != req.ExpiresAt.UTC().Truncate(time.Second) {
					t.Error("unexpected checkout metadata")
				}
				var encoded string
				if tc.method == "alipay.trade.app.pay" {
					action, ok := session.Next.(AppOrder)
					if !ok || action.ActionKind() != "sdk" {
						t.Fatal("expected mobile SDK order")
					}
					encoded = action.OrderString
				} else {
					action, ok := session.Next.(paykoi.Redirect)
					if !ok || action.ActionKind() != "redirect" || !strings.HasPrefix(action.URL, SandboxGateway+"?") {
						t.Fatal("expected sandbox redirect")
					}
					encoded = strings.TrimPrefix(action.URL, SandboxGateway+"?")
				}
				form, err := url.ParseQuery(encoded)
				if err != nil || form.Get("app_id") != "12345" || form.Get("sign_type") != "RSA2" ||
					form.Get("version") != "1.0" || form.Get("notify_url") != req.NotifyURL ||
					form.Has("return_url") != (req.ReturnURL != "") || form.Get("return_url") != req.ReturnURL {
					t.Fatal("invalid checkout form")
				}
				checkRequest(t, form, app, tc.method, callbacks)
				var biz map[string]string
				if err := json.Unmarshal([]byte(form.Get("biz_content")), &biz); err != nil {
					t.Fatal(err)
				}
				if biz["product_code"] != tc.product || biz["out_trade_no"] != req.OrderID ||
					biz["total_amount"] != "0.01" || biz["subject"] != req.Subject ||
					biz["time_expire"] != req.ExpiresAt.In(chinaTime).Format(time.DateTime) {
					t.Error("unexpected checkout parameters")
				}
			})
		}
	}
}

func TestStartValidation(t *testing.T) {
	c, _, _ := testClient(t)
	req := paykoi.StartRequest{Order: paykoi.CreateRequest{
		OrderID: "P_1", Subject: "Tea", Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 100},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, start := range []func(context.Context, paykoi.StartRequest) (paykoi.CheckoutSession, error){
		c.Start, c.StartWAP, c.StartApp,
	} {
		if _, err := start(ctx, req); !errors.Is(err, context.Canceled) {
			t.Error("ignored canceled context")
		}
		bad := req
		bad.IdempotencyKey = "unsupported"
		if _, err := start(t.Context(), bad); !errors.Is(err, paykoi.ErrUnsupported) {
			t.Error("ignored separate idempotency key")
		}
		bad = req
		bad.Order.Amount.Minor = 0
		if _, err := start(t.Context(), bad); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("accepted zero amount")
		}
		if session, err := start(t.Context(), req); err != nil || session.ExpiresAt != nil {
			t.Errorf("unexpected checkout without expiry: %v", err)
		}
	}
	req.Order.ReturnURL = "https://merchant.example/done"
	if _, err := c.StartApp(t.Context(), req); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Error("ignored app return URL")
	}
}

func TestCheckoutParams(t *testing.T) {
	now := time.Date(2026, 11, 12, 17, 0, 0, 1234, time.UTC)
	req := paykoi.CreateRequest{
		OrderID: "P_1", Subject: "Tea", Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: maxFen},
	}
	biz, err := checkoutParams(req, now)
	if err != nil || len(biz) != 3 || biz["total_amount"] != "100000000.00" {
		t.Fatal("expected only the shared fields")
	}
	for _, ttl := range []time.Duration{time.Minute, 15 * 24 * time.Hour} {
		req.ExpiresAt = now.Add(ttl)
		biz, err := checkoutParams(req, now)
		if err != nil || len(biz) != 4 || biz["time_expire"] != req.ExpiresAt.Add(8*time.Hour).Format(time.DateTime) {
			t.Errorf("unexpected checkout at expiry boundary %v", ttl)
		}
	}
}
