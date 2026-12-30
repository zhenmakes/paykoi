// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestQuery(t *testing.T) {
	c, app, provider := testClient(t)
	const raw = `{ "code": "10000", "msg":"ok\u0021", "out_trade_no":"A_123",
		"trade_no":"900", "trade_status":"TRADE_SUCCESS", "total_amount":"10.01" }`
	envelope := func(result string) string {
		return `{"alipay_trade_query_response":` + result + `, "sign":"` + signText(t, provider, result) + `"}`
	}
	reply := envelope(raw)
	code := http.StatusOK
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if r.Method != http.MethodPost || r.URL.String() != SandboxGateway || r.ParseForm() != nil {
			t.Fatal("expected a form POST to the sandbox")
		}
		if r.PostForm.Get("biz_content") != `{"out_trade_no":"A_123"}` {
			t.Fatal("unexpected query order")
		}
		checkRequest(t, r.PostForm, app, "alipay.trade.query", "")
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	got, err := c.Query(t.Context(), "A_123")
	want := paykoi.Payment{
		OrderID: "A_123", TradeID: "900", Status: paykoi.StatusPaid, RawStatus: "TRADE_SUCCESS",
		Amount: paykoi.Amount{Minor: 1001, Currency: paykoi.CNY},
	}
	if err != nil || got != want {
		t.Fatalf("expected original JSON bytes to verify: %v", err)
	}
	for _, tc := range []struct {
		name    string
		body    string
		wantErr error
	}{
		{"amount changed", strings.Replace(reply, "10.01", "10.02", 1), paykoi.ErrInvalidSignature},
		{"whitespace changed", strings.Replace(reply, "{ ", "{", 1), paykoi.ErrInvalidSignature},
		{"unsigned", `{"alipay_trade_query_response":` + raw + `}`, paykoi.ErrInvalidSignature},
		{"other order", envelope(strings.Replace(raw, "A_123", "B_123", 1)), paykoi.ErrInvalidResponse},
		{"other seller", envelope(strings.Replace(raw, `"msg":`, `"seller_id":"1", "msg":`, 1)), paykoi.ErrInvalidResponse},
		{"other currency", envelope(strings.Replace(raw, `"msg":`, `"trans_currency":"USD", "msg":`, 1)), paykoi.ErrInvalidResponse},
		{"empty trade ID", envelope(strings.Replace(raw, "900", "", 1)), paykoi.ErrInvalidResponse},
		{"precision loss", envelope(strings.Replace(raw, "10.01", "10.001", 1)), paykoi.ErrInvalidResponse},
		{"malformed", `{`, paykoi.ErrInvalidResponse},
		{"missing result", `{}`, paykoi.ErrInvalidResponse},
		{"oversized", reply + strings.Repeat(" ", 1<<20), paykoi.ErrInvalidResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reply = tc.body
			got, err := c.Query(t.Context(), "A_123")
			if !errors.Is(err, tc.wantErr) || got.Status != paykoi.StatusUnknown {
				t.Errorf("expected unknown result with %v, got %s, %v", tc.wantErr, got.Status, err)
			}
		})
	}
	reply = envelope(`{"code":"40004","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"private detail"}`)
	got, err = c.Query(t.Context(), "A_123")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "40004" || apiErr.SubCode != "ACQ.TRADE_NOT_EXIST" ||
		strings.Contains(err.Error(), "private detail") || got.Status != paykoi.StatusUnknown {
		t.Error("expected redacted signed API error with unknown status")
	}
	code = http.StatusServiceUnavailable
	if got, err = c.Query(t.Context(), "A_123"); !errors.Is(err, paykoi.ErrInvalidResponse) || got.Status != paykoi.StatusUnknown {
		t.Error("expected unknown status on HTTP error")
	}
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		r.Body.Close()
		return nil, context.DeadlineExceeded
	})
	if got, err = c.Query(t.Context(), "A_123"); !errors.Is(err, context.DeadlineExceeded) || got.Status != paykoi.StatusUnknown {
		t.Error("expected unknown status on timeout")
	}
	if _, err = c.Query(t.Context(), ""); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Error("accepted missing order number")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = c.Query(ctx, "A_123"); !errors.Is(err, context.Canceled) {
		t.Error("ignored cancellation")
	}
}
