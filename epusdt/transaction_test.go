// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package epusdt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

const (
	gateway = "https://pay.example.com"
	secret  = "epusdt_secret_key"
	tradeID = "20260523171652123456001"
	created = `{"status_code":200,"message":"success","data":{
		"trade_id":"20260523171652123456001","order_id":"ORD202605230001",
		"amount":100,"currency":"CNY","actual_amount":14.29,
		"receive_address":"TTestTronAddress001","token":"USDT","status":1,
		"expiration_time":1779530812,
		"payment_url":"https://pay.example.com/pay/checkout-counter/20260523171652123456001"}}`
)

func order() paykoi.CreateRequest {
	return paykoi.CreateRequest{
		OrderID: "ORD202605230001", Subject: "VIP", Amount: paykoi.Amount{Minor: 10000, Currency: paykoi.CNY},
		NotifyURL: "https://merchant.example/notify", ReturnURL: "https://merchant.example/return",
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func client(t *testing.T, transport transportFunc) *Client {
	t.Helper()
	if transport == nil {
		transport = func(*http.Request) (*http.Response, error) {
			t.Fatal("unexpected HTTP request")
			return nil, nil
		}
	}
	c, err := New(Config{BaseURL: gateway + "/", PID: "1000", SecretKey: secret, Transport: transport})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func reply(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func TestConfig(t *testing.T) {
	cfg := Config{BaseURL: gateway, PID: "1000", SecretKey: secret}
	for _, url := range []string{"", "http://pay.example.com", gateway + "/path", gateway + "?a=1", gateway + "#x", "https://a:b@pay.example.com"} {
		bad := cfg
		bad.BaseURL = url
		if _, err := New(bad); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Errorf("accepted %q", url)
		}
	}
	for _, bad := range []Config{
		{BaseURL: gateway, PID: "1000"}, {BaseURL: gateway, SecretKey: secret},
		{BaseURL: gateway, PID: "x&y", SecretKey: secret}, {BaseURL: gateway, PID: "1000", SecretKey: " "},
	} {
		if _, err := New(bad); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("accepted invalid merchant configuration")
		}
	}
	c := client(t, nil)
	for _, value := range []any{cfg, c, *c} {
		raw, err := json.Marshal(value)
		if err != nil || strings.Contains(fmt.Sprintf("%+v %#v %s", value, value, raw), secret) {
			t.Fatal("configuration leaked a credential")
		}
	}
}

// Fixed vectors from https://epusdt.com/zh/api/payment.
func TestCreateTransaction(t *testing.T) {
	c := client(t, func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != gateway+"/payments/gmpay/v1/order/create-transaction" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Fatal("wrong create request")
		}
		raw, err := io.ReadAll(r.Body)
		var got map[string]any
		if err != nil || json.Unmarshal(raw, &got) != nil || len(got) != 10 || got["amount"] != float64(100) ||
			got["pid"] != "1000" || got["token"] != "usdt" || got["network"] != "tron" || got["currency"] != "cny" ||
			got["signature"] != "6f874b1919d95081835e2809b620e354a5866f5a6dbb2e432d1627f1eb10059d" ||
			strings.Contains(string(raw), secret) {
			t.Fatal("create differs from official vector")
		}
		return reply(created), nil
	})
	got, err := c.CreateTransaction(t.Context(), order())
	want := Transaction{
		TradeID: tradeID, OrderID: order().OrderID, Amount: order().Amount, ActualAmount: "14.29",
		ReceiveAddress: "TTestTronAddress001", ExpiresAt: time.Unix(1779530812, 0).UTC(),
		PaymentURL: gateway + "/pay/checkout-counter/" + tradeID,
	}
	if err != nil || got != want {
		t.Fatalf("create = %+v, %v", got, err)
	}
}

func TestFractionalAmounts(t *testing.T) {
	for minor, amount := range map[int64]string{2: "0.02", 101: "1.01", 110: "1.1", 105050: "1050.5"} {
		req := order()
		req.ReturnURL, req.Subject, req.Amount.Minor = "", "", minor
		c := client(t, func(r *http.Request) (*http.Response, error) {
			raw, _ := io.ReadAll(r.Body)
			got, err := decodeFields(raw)
			if err != nil || len(got) != 8 || got["amount"] != json.Number(amount) || got["name"] != nil || got["redirect_url"] != nil {
				t.Fatal("wrong amount or optional parameters")
			}
			return reply(strings.NewReplacer(`"amount":100`, `"amount":`+amount, "14.29", "0.0000010").Replace(created)), nil
		})
		got, err := c.CreateTransaction(t.Context(), req)
		if err != nil || got.Amount != req.Amount || got.ActualAmount != "0.000001" {
			t.Errorf("minor %d: got %+v, %v", minor, got, err)
		}
	}
}

func TestInvalidOrder(t *testing.T) {
	c := client(t, nil)
	for _, modify := range []func(*paykoi.CreateRequest){
		func(r *paykoi.CreateRequest) { r.OrderID = strings.Repeat("x", 33) },
		func(r *paykoi.CreateRequest) { r.OrderID = "" },
		func(r *paykoi.CreateRequest) { r.Amount.Minor = 1 },
		func(r *paykoi.CreateRequest) { r.Amount.Currency = "USD" },
		func(r *paykoi.CreateRequest) { r.NotifyURL = "" },
		func(r *paykoi.CreateRequest) { r.ReturnURL = "javascript:alert(1)" },
		func(r *paykoi.CreateRequest) { r.ExpiresAt = time.Now() },
	} {
		req := order()
		modify(&req)
		if _, err := c.CreateTransaction(t.Context(), req); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatalf("invalid request: %v", err)
		}
	}
}

func TestInvalidCreateReply(t *testing.T) {
	for old, changed := range map[string]string{
		"200": "10002", order().OrderID: "other", `"amount":100`: `"amount":100.001`,
		"CNY": "USD", "14.29": "0.0000001", "USDT": "USDC", "TTestTronAddress001": "OKPAY",
		`"status":1`: `"status":4`, "1779530812": "1779530812000", gateway: "https://elsewhere.example",
		"/pay/checkout-counter/": "/pay/return/", tradeID: "../", `"currency"`: `"network":"solana","currency"`,
		`"token"`: `"token":"USDT","token"`, `"actual_amount":14.29`: `"actual_amount":"14.29"`,
		`"amount":`: `"amount":1,"fake":`, "success": strings.Repeat("a", maxBody),
	} {
		body := strings.ReplaceAll(created, old, changed)
		c := client(t, func(*http.Request) (*http.Response, error) { return reply(body), nil })
		if got, err := c.CreateTransaction(t.Context(), order()); !errors.Is(err, paykoi.ErrInvalidResponse) || got != (Transaction{}) {
			t.Errorf("accepted inconsistent %q", old)
		}
	}
}

func TestNoRedirectOrDiagnosticLeak(t *testing.T) {
	for _, failure := range []error{nil, errors.New(secret), context.Canceled, context.DeadlineExceeded} {
		calls := 0
		c := client(t, func(*http.Request) (*http.Response, error) {
			calls++
			if failure != nil {
				return nil, failure
			}
			r := reply(strings.Replace(created, "success", secret, 1))
			r.StatusCode = http.StatusTemporaryRedirect
			r.Header = http.Header{"Location": {"https://elsewhere.example/"}}
			return r, nil
		})
		_, err := c.CreateTransaction(t.Context(), order())
		if calls != 1 || err == nil || strings.Contains(err.Error(), secret) ||
			((failure == context.Canceled || failure == context.DeadlineExceeded) && !errors.Is(err, failure)) {
			t.Fatal("redirect, retry, or unsafe error")
		}
	}
}

func TestCheckStatus(t *testing.T) {
	for i := 0; i <= 7; i++ {
		c := client(t, func(r *http.Request) (*http.Response, error) {
			if r.Method != "GET" || r.URL.String() != gateway+"/pay/check-status/"+tradeID || r.Body != nil {
				t.Fatal("unexpected status request")
			}
			return reply(fmt.Sprintf(`{"status_code":200,"data":{"trade_id":%q,"status":%d}}`, tradeID, i)), nil
		})
		got, err := c.CheckStatus(t.Context(), tradeID)
		if (i == 0 || i == 7) && err == nil || (i >= 1 && i <= 6) && (err != nil || got != i) {
			t.Errorf("status %d = %d, %v", i, got, err)
		}
	}
	if _, err := client(t, nil).CheckStatus(t.Context(), "../"); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("invalid trade ID accepted")
	}
	c := client(t, func(*http.Request) (*http.Response, error) {
		return reply(`{"status_code":200,"data":{"trade_id":"other","status":2}}`), nil
	})
	if _, err := c.CheckStatus(t.Context(), tradeID); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Fatal("mismatched trade ID accepted")
	}
}
