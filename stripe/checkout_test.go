// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package stripe

import (
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

const (
	sessionID  = "cs_test_synthetic"
	sessionURL = "https://checkout.stripe.com/c/pay/" + sessionID + "#opaque"
)

func orderRequest() paykoi.StartRequest {
	return paykoi.StartRequest{
		Order: paykoi.CreateRequest{
			OrderID: "order_123", Subject: "Test & 测试 + 1",
			Amount:    paykoi.Amount{Minor: 1234, Currency: "USD"},
			ReturnURL: "https://example.test/orders?t=a%2Bb", ExpiresAt: time.Now().Add(time.Hour),
		},
		IdempotencyKey: rand.Text(),
	}
}

func sessionBody(req paykoi.StartRequest) string {
	o := req.Order
	amount, _ := unitAmount(o.Amount)
	expiry := o.ExpiresAt
	if expiry.IsZero() {
		expiry = time.Now().Add(24 * time.Hour)
	}
	return fmt.Sprintf(`{"object":"checkout.session","id":%q,"url":%q,"livemode":false,"mode":"payment",
		"client_reference_id":%q,"currency":%q,"amount_total":%d,"expires_at":%d,
		"status":"open","payment_status":"unpaid","payment_intent":null}`,
		sessionID, sessionURL, o.OrderID, strings.ToLower(o.Amount.Currency), amount, expiry.Unix())
}

func TestStart(t *testing.T) {
	for _, tc := range []struct {
		currency, unit string
	}{
		{"USD", "1234"}, {"EUR", "1234"}, {"CNY", "1234"}, {"JPY", "1234"}, {"ISK", "123400"}, {"UGX", "123400"},
	} {
		t.Run(tc.currency, func(t *testing.T) {
			req := orderRequest()
			req.Order.Amount.Currency = tc.currency
			if tc.currency == "JPY" {
				req.Order.ExpiresAt = time.Time{}
			}
			var label string
			for range 2 {
				// A second client simulates an application restart.
				c := testClient(t, func(r *http.Request) (*http.Response, error) {
					if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1/checkout/sessions" ||
						r.Header.Get("Idempotency-Key") != req.IdempotencyKey || r.ParseForm() != nil {
						t.Fatal("wrong create request")
					}
					want := map[string]string{
						"client_reference_id": req.Order.OrderID, "mode": "payment",
						"success_url": req.Order.ReturnURL, "cancel_url": req.Order.ReturnURL,
						"adaptive_pricing[enabled]": "false", "line_items[0][quantity]": "1",
						"line_items[0][price_data][currency]":           strings.ToLower(tc.currency),
						"line_items[0][price_data][unit_amount]":        tc.unit,
						"line_items[0][price_data][product_data][name]": req.Order.Subject,
					}
					if !req.Order.ExpiresAt.IsZero() {
						want["expires_at"] = strconv.FormatInt(req.Order.ExpiresAt.Unix(), 10)
					}
					for k, v := range want {
						if r.PostForm.Get(k) != v {
							t.Fatalf("bad value for %s", k)
						}
					}
					for k := range r.PostForm {
						if strings.HasPrefix(k, "payment_method_types") || (k == "expires_at" && req.Order.ExpiresAt.IsZero()) {
							t.Fatalf("unexpected field %s", k)
						}
					}
					next := r.PostForm.Get("integration_identifier")
					if !regexp.MustCompile(`^paykoi_checkout_[a-z]{8}$`).MatchString(next) || (label != "" && next != label) {
						t.Fatal("missing or unstable integration label")
					}
					label = next
					return reply(sessionBody(req)), nil
				})
				got, err := c.Start(t.Context(), req)
				if err != nil || got.SessionID != sessionID || got.Account.Provider != "stripe" ||
					got.Account.Environment != "test" || got.Next != (paykoi.Redirect{URL: sessionURL}) ||
					got.Ref != (paykoi.PaymentRef{OrderID: req.Order.OrderID}) || got.ExpiresAt == nil ||
					(!req.Order.ExpiresAt.IsZero() && got.ExpiresAt.Unix() != req.Order.ExpiresAt.Unix()) {
					t.Fatalf("invalid checkout: %v", err)
				}
			}
		})
	}
}

func TestStartValidation(t *testing.T) {
	c := testClient(t, nil)
	for _, bad := range []func(*paykoi.StartRequest){
		func(r *paykoi.StartRequest) { r.IdempotencyKey = "" },
		func(r *paykoi.StartRequest) { r.IdempotencyKey = strings.Repeat("k", 256) },
		func(r *paykoi.StartRequest) { r.IdempotencyKey = "k\r\nother:header" },
		func(r *paykoi.StartRequest) { r.Order.OrderID = " " },
		func(r *paykoi.StartRequest) { r.Order.OrderID = strings.Repeat("A", 201) },
		func(r *paykoi.StartRequest) { r.Order.Subject = "\n" },
		func(r *paykoi.StartRequest) { r.Order.Amount.Minor = 0 },
		func(r *paykoi.StartRequest) { r.Order.Amount.Minor = 1 << 62 },
		func(r *paykoi.StartRequest) { r.Order.Amount.Currency = "usd" },
		func(r *paykoi.StartRequest) { r.Order.Amount.Currency = "ZZZ" },
		func(r *paykoi.StartRequest) { r.Order.ReturnURL = "" },
		func(r *paykoi.StartRequest) { r.Order.ReturnURL = "http://localhost.example.test/" },
		func(r *paykoi.StartRequest) { r.Order.ReturnURL = "https://user@shop.example.test/" },
		func(r *paykoi.StartRequest) { r.Order.ExpiresAt = time.Now().Add(29 * time.Minute) },
		func(r *paykoi.StartRequest) { r.Order.ExpiresAt = time.Now().Add(25 * time.Hour) },
	} {
		req := orderRequest()
		bad(&req)
		if _, err := c.Start(t.Context(), req); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatal("expected invalid request")
		}
	}
	req := orderRequest()
	req.Order.NotifyURL = "https://shop.example.test/notify"
	if _, err := c.Start(t.Context(), req); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Fatal("accepted a per-order webhook")
	}
	for _, origin := range []string{"http://localhost:8080", "http://127.0.0.1", "http://[::1]:4321/return"} {
		if !c.validReturnURL(origin) {
			t.Fatal("expected loopback URL")
		}
	}
	for _, id := range []string{"", "cs_live_order", "cs_test_", "cs_test_../a", "cs_test_id?x=y", "pi_123"} {
		if _, err := c.LookupSession(t.Context(), id); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatal("unsafe lookup ID")
		}
	}
}

func TestResume(t *testing.T) {
	req := orderRequest()
	req.Order.ExpiresAt = time.Now().Add(time.Minute)
	calls := 0
	c := testClient(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/checkout/sessions/"+sessionID || r.Header.Get("Idempotency-Key") != "" {
			t.Fatal("resume must only retrieve an existing session")
		}
		return reply(sessionBody(req)), nil
	})
	o := req.Order
	o.Subject, o.ReturnURL = "", ""
	out, err := c.Resume(t.Context(), sessionID, o)
	if err != nil || out.SessionID != sessionID || out.Next != (paykoi.Redirect{URL: sessionURL}) || calls != 1 {
		t.Fatalf("resume failed: %v", err)
	}
}

func TestCheckoutRejectsMismatchedResponse(t *testing.T) {
	req := orderRequest()
	raw := sessionBody(req)
	exp := strconv.FormatInt(req.Order.ExpiresAt.Unix(), 10)
	for _, bad := range [][2]string{
		{sessionURL, "https://checkout.stripe.com.other.test/path"},
		{sessionURL, "https://other.test@checkout.stripe.com/"},
		{sessionURL, "http://checkout.stripe.com/"},
		{sessionURL, "https://checkout.stripe.com:8443/"},
		{sessionID, "cs_live_example"},
		{`"livemode":false,`, ""}, {`"livemode":false`, `"livemode":true`},
		{`"livemode":false`, `"livemode":true,"livemode":false`},
		{`"payment"`, `"subscription"`}, {req.Order.OrderID, "another"},
		{`"amount_total":1234`, `"amount_total":1235`}, {`"usd"`, `"eur"`},
		{`"open"`, `"complete"`}, {`"open"`, `"expired"`}, {`"unpaid"`, `"paid"`},
		{exp, "1"}, {exp, strconv.FormatInt(req.Order.ExpiresAt.Unix()+1, 10)},
	} {
		body := strings.Replace(raw, bad[0], bad[1], 1)
		c := testClient(t, func(*http.Request) (*http.Response, error) { return reply(body), nil })
		out, err := c.Start(t.Context(), req)
		if !errors.Is(err, paykoi.ErrInvalidResponse) || out.Next != nil {
			t.Fatalf("created invalid session for %s", bad[0])
		}
		out, err = c.Resume(t.Context(), sessionID, req.Order)
		if !errors.Is(err, paykoi.ErrInvalidResponse) || out.Next != nil {
			t.Fatalf("resumed invalid session for %s", bad[0])
		}
	}
}

func TestLookupSession(t *testing.T) {
	req := orderRequest()
	for _, tc := range []struct {
		status, payment, intent string
		state                   paykoi.PaymentState
	}{
		{"open", "unpaid", "null", paykoi.PaymentPending},
		{"complete", "unpaid", `"pi_123"`, paykoi.PaymentPending},
		{"expired", "unpaid", "null", paykoi.PaymentClosed},
		{"complete", "paid", `"pi_123"`, paykoi.PaymentPaid},
		{"complete", "paid", `{"id":"pi_123","object":"payment_intent","livemode":false,"status":"succeeded","amount_received":1234,"currency":"usd"}`, paykoi.PaymentPaid},
		{"complete", "no_payment_required", "null", paykoi.PaymentUnknown},
		{"future", "unpaid", "null", paykoi.PaymentUnknown},
	} {
		body := strings.NewReplacer(`"open"`, strconv.Quote(tc.status), `"unpaid"`, strconv.Quote(tc.payment), "null", tc.intent).Replace(sessionBody(req))
		c := testClient(t, func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/checkout/sessions/"+sessionID {
				t.Fatal("unexpected lookup request")
			}
			return reply(body), nil
		})
		p, err := c.LookupSession(t.Context(), sessionID)
		want := paykoi.PaymentRef{OrderID: req.Order.OrderID}
		if tc.intent != "null" {
			want.PaymentID = "pi_123"
		}
		if err != nil || p.Account != (paykoi.AccountRef{Provider: "stripe", Environment: "test"}) || p.State != tc.state || p.RawStatus != tc.status || p.RawSubStatus != tc.payment ||
			p.Ref != want || p.Amount != req.Order.Amount || p.PaidAt != nil {
			t.Fatalf("lookup %s/%s: %+v %v", tc.status, tc.payment, p, err)
		}
	}
}

func TestLookupRejectsInvalidPayment(t *testing.T) {
	paid := strings.NewReplacer(`"open"`, `"complete"`, `"unpaid"`, `"paid"`, "null", `"pi_123"`).Replace(sessionBody(orderRequest()))
	for _, bad := range [][2]string{
		{sessionID, "cs_test_other"}, {"checkout.session", "charge"}, {"order_123", ""},
		{`"livemode":false`, `"livemode":null`}, {`"complete"`, `"open"`},
		{`"usd"`, `"ugx"`}, {`"amount_total":1234`, `"amount_total":0`},
		{`"pi_123"`, "null"}, {"pi_123", "ch_charge"}, {"pi_123", "pi_123_secret_private"},
		{`"pi_123"`, `{"id":"pi_123","livemode":true}`},
		{`"pi_123"`, `{"id":"pi_123","amount":1235}`},
		{`"pi_123"`, `{"id":"pi_123","object":"payment_intent","status":"succeeded","amount_received":0}`},
		{`"pi_123"`, `{"id":"pi_123","currency":"eur"}`},
		{`"pi_123"`, `{"id":"pi_123","status":"requires_capture"}`},
		{`"pi_123"`, `{"id":"pi_123","transfer_data":{"destination":"acct_123"}}`},
	} {
		c := testClient(t, func(*http.Request) (*http.Response, error) {
			return reply(strings.Replace(paid, bad[0], bad[1], 1)), nil
		})
		if got, err := c.LookupSession(t.Context(), sessionID); !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.PaymentUnknown {
			t.Fatalf("accepted conflicting %s", bad[0])
		}
	}
}
