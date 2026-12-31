// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"crypto/rsa"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func v3Client(t *testing.T) (*Client, *rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	app, provider := newKey(t), newKey(t)
	cfg := testConfig(app, provider)
	for _, version := range []Protocol{"", "V3", "1.0", "v4"} {
		if _, err := NewWithProtocol(cfg, version); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatalf("accepted protocol %q", version)
		}
	}
	c, err := NewWithProtocol(cfg, V3)
	if err != nil {
		t.Fatal(err)
	}
	return c, app, provider
}

func v3Response(t *testing.T, provider *rsa.PrivateKey, status int, body string) *http.Response {
	t.Helper()
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	h := http.Header{}
	h.Set("Alipay-Timestamp", ts)
	h.Set("Alipay-Nonce", "provider-nonce")
	h.Set("Alipay-Signature", signText(t, provider, ts+"\nprovider-nonce\n"+body+"\n"))
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func TestV3TradeRequests(t *testing.T) {
	c, app, provider := v3Client(t)
	const query = `{"out_trade_no":"A_123"}`
	const lookup = `{"out_request_no":"R1","out_trade_no":"A_123"}`
	steps := []struct{ path, request, response string }{
		{"precreate", `{"notify_url":"https://merchant.example/notify","out_trade_no":"A_123","product_code":"FACE_TO_FACE_PAYMENT","subject":"茶","total_amount":"10.01"}`, `{"out_trade_no":"A_123","qr_code":"https://qr.example/1"}`},
		{"query", query, `{ ` + tradeFields + `,"trade_status":"TRADE_SUCCESS","total_amount":"10.01","send_pay_date":"2026-11-03 18:00:00" }`},
		{"refund", `{"out_request_no":"R1","out_trade_no":"A_123","refund_amount":"1.01"}`, `{` + tradeFields + `,"fund_change":"Y","refund_fee":"3.40"}`},
		{"fastpay/refund/query", lookup, `{` + tradeFields + `,"out_request_no":"R1","refund_status":"REFUND_SUCCESS","refund_amount":"1.01"}`},
		{"close", `{"out_trade_no":"A_456"}`, `{"out_trade_no":"A_456","trade_no":"2014112611001004680073956709"}`},
	}
	authHeader := regexp.MustCompile(`^ALIPAY-SHA256withRSA (app_id=12345,nonce=([a-f0-9]{32}),timestamp=([0-9]{13})),sign=(.+)$`)
	seen := map[string]bool{}
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if len(steps) == 0 {
			t.Fatal("unexpected POST")
		}
		step := steps[0]
		steps = steps[1:]
		path := "/v3/alipay/trade/" + step.path
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "POST" || r.URL.String() != "https://openapi-sandbox.dl.alipaydev.com"+path ||
			string(body) != step.request || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("unexpected V3 request for %s", step.path)
		}
		matches := authHeader.FindStringSubmatch(r.Header.Get("Authorization"))
		if matches == nil || seen[matches[2]] {
			t.Fatal("missing or repeated V3 credentials")
		}
		seen[matches[2]] = true
		ms, _ := strconv.ParseInt(matches[3], 10, 64)
		if time.Since(time.UnixMilli(ms)).Abs() > time.Minute || matches[4] != signText(t, app, matches[1]+"\nPOST\n"+path+"\n"+string(body)+"\n") {
			t.Fatalf("invalid V3 request signature for %s", step.path)
		}
		return v3Response(t, provider, 200, step.response), nil
	})
	ctx := t.Context()
	req := paykoi.StartRequest{Order: paykoi.CreateRequest{OrderID: "A_123", Subject: "茶", Amount: paykoi.Amount{Minor: 1001, Currency: paykoi.CNY}, NotifyURL: "https://merchant.example/notify"}}
	session, err := c.StartQR(ctx, req)
	if err != nil || session.Next != (paykoi.QRCode{Content: "https://qr.example/1"}) || session.Next.ActionKind() != "qr_code" {
		t.Fatalf("QR: %v", err)
	}
	p, err := c.Lookup(ctx, session.Ref)
	if err != nil || p.Ref.TradeID != operationTrade || p.State != paykoi.PaymentPaid || p.Captured == nil || *p.Captured != req.Order.Amount ||
		p.PaidAt != nil || p.SellerReceivedAt == nil || p.SellerReceivedAt.Format(time.RFC3339) != "2026-11-03T10:00:00Z" {
		t.Fatalf("payment: %+v, %v", p, err)
	}
	refundRef := paykoi.RefundRef{Payment: session.Ref, RequestID: "R1"}
	refund, err := c.Refund(ctx, paykoi.RefundRequest{Ref: refundRef, Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 101}})
	if err != nil || refund.State != paykoi.OperationSucceeded || refund.Amount != nil || refund.RefundedTotal == nil || refund.RefundedTotal.Minor != 340 {
		t.Fatalf("refund: %+v, %v", refund, err)
	}
	detail, err := c.LookupRefund(ctx, refundRef)
	if err != nil || detail.State != paykoi.OperationSucceeded || detail.Amount == nil || detail.Amount.Minor != 101 || detail.RefundedTotal != nil {
		t.Fatalf("refund details: %+v, %v", detail, err)
	}
	closeResult, err := c.Close(ctx, paykoi.CloseRequest{Ref: paykoi.PaymentRef{OrderID: "A_456"}})
	if err != nil || closeResult.State != paykoi.OperationSucceeded || closeResult.RawStatus != "" || len(steps) != 0 {
		t.Fatalf("close: %+v, %v", closeResult, err)
	}
}

func TestV3AuthenticatesRawResponse(t *testing.T) {
	c, _, provider := v3Client(t)
	const body = `{ ` + tradeFields + `,"trade_status":"TRADE_SUCCESS","total_amount":"1.00"}`
	for _, test := range []struct {
		name   string
		change func(*http.Response)
	}{
		{"unsigned", func(r *http.Response) { r.Header.Del("Alipay-Signature") }},
		{"missing timestamp", func(r *http.Response) { r.Header.Del("Alipay-Timestamp") }},
		{"nonce modified", func(r *http.Response) { r.Header.Set("Alipay-Nonce", "changed") }},
		{"repeated signature", func(r *http.Response) { r.Header.Add("Alipay-Signature", r.Header.Get("Alipay-Signature")) }},
		{"body modified", func(r *http.Response) { r.Body = io.NopCloser(strings.NewReader(strings.Replace(body, "{ ", "{", 1))) }},
		{"stale", func(r *http.Response) {
			ts := strconv.FormatInt(time.Now().Add(-6*time.Minute).UnixMilli(), 10)
			r.Header.Set("Alipay-Timestamp", ts)
			r.Header.Set("Alipay-Signature", signText(t, provider, ts+"\nprovider-nonce\n"+body+"\n"))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			attempts := 0
			c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				attempts++
				res := v3Response(t, provider, 200, body)
				test.change(res)
				return res, nil
			})
			p, err := c.Query(t.Context(), "A_123")
			if attempts != 1 || !errors.Is(err, paykoi.ErrInvalidSignature) || p.Status != paykoi.StatusUnknown {
				t.Fatalf("untrusted response: %v", err)
			}
		})
	}
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		return v3Response(t, provider, 400, `{"code":"ACQ.TRADE_NOT_EXIST","message":"private detail"}`), nil
	})
	_, err := c.Lookup(t.Context(), paykoi.PaymentRef{OrderID: "A_123"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != "ACQ.TRADE_NOT_EXIST" || strings.Contains(err.Error(), "private detail") {
		t.Fatal("expected authenticated API error")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = c.Query(ctx, "A_123"); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestLookupReferencesAndUnknown(t *testing.T) {
	c, expect := operationClient(t)
	for _, ref := range []paykoi.PaymentRef{{}, {OrderID: "bad order"}, {TradeID: "\t"}, {PaymentID: "other"}} {
		if _, err := c.Lookup(t.Context(), ref); err == nil {
			t.Fatal("invalid payment reference")
		}
	}
	for _, tc := range []struct {
		fields  string
		state   paykoi.PaymentState
		invalid bool
	}{
		{tradeFields + `,"trade_status":"TRADE_CLOSED"`, paykoi.PaymentUnknown, false},
		{tradeFields + `,"trade_status":"NEW_STATE"`, paykoi.PaymentUnknown, false},
		{tradeFields + `,"trade_status":"TRADE_SUCCESS","additional_status":"SELLER_NOT_RECEIVED"`, paykoi.PaymentUnknown, false},
		{`"out_trade_no":"A_123","trade_status":"WAIT_BUYER_PAY"`, paykoi.PaymentPending, false},
		{`"out_trade_no":"A_123","trade_status":"TRADE_SUCCESS"`, paykoi.PaymentUnknown, true},
		{tradeFields + `,"trade_status":"WAIT_BUYER_PAY","send_pay_date":"2026-01-01 12:00:00"`, paykoi.PaymentUnknown, true},
		{tradeFields + `,"trade_status":"TRADE_SUCCESS","trade_status":"TRADE_SUCCESS"`, paykoi.PaymentUnknown, true},
		{tradeFields + `,"trade_status":"TRADE_SUCCESS","TOTAL_AMOUNT":"1"`, paykoi.PaymentUnknown, true},
		{tradeFields + `,"trade_status":"TRADE_SUCCESS","seller_id":null`, paykoi.PaymentUnknown, true},
	} {
		expect(operationStep{method: "alipay.trade.query", biz: `{"out_trade_no":"A_123"}`, response: `{"code":"10000","total_amount":"10.01",` + tc.fields + `}`})
		p, err := c.Lookup(t.Context(), paykoi.PaymentRef{OrderID: "A_123"})
		if p.State != tc.state || (err != nil) != tc.invalid || (!tc.invalid && p.RawStatus == "") || p.Captured != nil {
			t.Fatalf("lookup: %+v, %v", p, err)
		}
	}
}
