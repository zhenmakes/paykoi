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
	"time"

	"github.com/zhenmakes/paykoi"
)

func TestCancel(t *testing.T) {
	c, expect := operationClient(t)
	req := paykoi.CancelRequest{Ref: paykoi.PaymentRef{OrderID: "A_123"}}
	step := operationStep{method: "alipay.trade.cancel", biz: `{"out_trade_no":"A_123"}`}
	for _, tc := range []struct {
		fields string
		state  paykoi.OperationState
		action paykoi.CancelAction
		raw    string
		retry  bool
	}{
		{tradeFields + `,"retry_flag":"N","action":"close"`, paykoi.OperationSucceeded, paykoi.CancelClosed, "close", false},
		{tradeFields + `,"retry_flag":"N","action":"refund"`, paykoi.OperationSucceeded, paykoi.CancelRefunded, "refund", false},
		{`"out_trade_no":"A_123","retry_flag":"N"`, paykoi.OperationUnknown, "", "", false},
		{`"out_trade_no":"A_123","retry_flag":"Y"`, paykoi.OperationUnknown, "", "", true},
		{tradeFields + `,"retry_flag":"Y","action":"refund"`, paykoi.OperationUnknown, "", "refund", true},
		{tradeFields + `,"retry_flag":"N","action":"future"`, paykoi.OperationUnknown, "", "future", false},
		{tradeFields + `,"retry_flag":"N"`, paykoi.OperationUnknown, "", "", false},
	} {
		step.response = `{"code":"10000",` + tc.fields + `}`
		expect(step)
		got, err := c.Cancel(t.Context(), req)
		wantRef := req.Ref
		if strings.HasPrefix(tc.fields, tradeFields) {
			wantRef.TradeID = operationTrade
		}
		if err != nil || got.State != tc.state || got.Action != tc.action || got.RawStatus != tc.raw ||
			got.RetryRequested != tc.retry || got.Ref != wantRef || got.Account != c.account() || got.OperationID != "" {
			t.Fatalf("cancel %s: %+v, %v", tc.fields, got, err)
		}
	}
}

func TestCancelRetryOnAPIError(t *testing.T) {
	c, expect := operationClient(t)
	req := paykoi.CancelRequest{Ref: paykoi.PaymentRef{OrderID: "A_123"}}
	step := operationStep{method: "alipay.trade.cancel", biz: `{"out_trade_no":"A_123"}`}
	for _, tc := range []struct {
		fields string
		retry  bool
	}{
		{`"retry_flag":"Y"`, true},
		{`"retry_flag":"Y","out_trade_no":"A_123"`, true},
		{`"retry_flag":"Y",` + tradeFields, true},
		{`"retry_flag":"Y","out_trade_no":"B_123"`, false},
		{`"retry_flag":"Y","trade_no":"different"`, false},
		{`"retry_flag":"Y","out_trade_no":"A_123","trade_no":"!"`, false},
		{`"retry_flag":"N",` + tradeFields, false},
		{tradeFields, false},
	} {
		step.response = `{"code":"20000","sub_code":"ACQ.SYSTEM_ERROR","action":"refund",` + tc.fields + `}`
		expect(step)
		got, err := c.Cancel(t.Context(), req)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "20000" || apiErr.SubCode != "ACQ.SYSTEM_ERROR" ||
			got.RetryRequested != tc.retry || got.State != paykoi.OperationUnknown || got.Action != "" ||
			got.RawStatus != "" || got.UpdatedAt != nil || got.Ref != req.Ref {
			t.Fatalf("signed cancel error %s: %+v, %v", tc.fields, got, err)
		}
	}
}

func TestCancelRejectsInvalid(t *testing.T) {
	c, expect := operationClient(t)
	ctx := t.Context()
	req := paykoi.CancelRequest{Ref: paykoi.PaymentRef{OrderID: "A_123"}}
	step := operationStep{method: "alipay.trade.cancel", biz: `{"out_trade_no":"A_123"}`}
	check := func(want error) {
		t.Helper()
		expect(step)
		got, err := c.Cancel(ctx, req)
		if !errors.Is(err, want) || got.State != paykoi.OperationUnknown || got.Action != "" ||
			got.RetryRequested || got.Ref != req.Ref || strings.Contains(err.Error(), "private") {
			t.Fatalf("expected unresolved cancel and %v, got %+v, %v", want, got, err)
		}
	}
	const closeFields = tradeFields + `,"retry_flag":"N","action":"close"`
	for _, fields := range []string{
		`"retry_flag":"N"`, `"out_trade_no":"B_123","retry_flag":"Y"`,
		`"out_trade_no":"A_123","action":"refund","retry_flag":"N"`,
		tradeFields + `,"action":"refund"`, tradeFields + `,"action":"close","retry_flag":"private"`,
		strings.Replace(closeFields, "A_123", "B_123", 1),
		closeFields + `,"action":"refund"`, closeFields + `,"seller_id":"other"`,
		closeFields + `,"gmt_refund_pay":"2026-11-01 10:15:00"`, closeFields + `,"refund_settlement_id":"S1"`,
		tradeFields + `,"retry_flag":"N","action":"refund","gmt_refund_pay":"private"`,
	} {
		step.response = `{"code":"10000",` + fields + `}`
		check(paykoi.ErrInvalidResponse)
	}
	step.response = `{"code":"40004","sub_code":"ACQ.CANCEL_NOT_ALLOWED","sub_msg":"private"}`
	expect(step)
	got, err := c.Cancel(ctx, req)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.SubCode != "ACQ.CANCEL_NOT_ALLOWED" || got.State != paykoi.OperationUnknown ||
		got.Action != "" || strings.Contains(err.Error(), "private") {
		t.Fatal("expected signed API error, without automatic refund or retry")
	}
	step.response = `{"code":"20000","retry_flag":"Y","seller_id":"other"}`
	check(paykoi.ErrInvalidResponse)
	step.response, step.tamper = `{"code":"20000","retry_flag":"Y"}`, true
	check(paykoi.ErrInvalidSignature)
	step.response = `{"code":"10000",` + closeFields + `}`
	check(paykoi.ErrInvalidSignature)
	step.err = context.DeadlineExceeded
	check(context.DeadlineExceeded)
}

func TestCancelReferences(t *testing.T) {
	c, expect := operationClient(t)
	ctx := t.Context()
	if _, err := c.Cancel(ctx, paykoi.CancelRequest{}); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("accepted an empty cancellation reference")
	}
	req := paykoi.CancelRequest{Ref: paykoi.PaymentRef{OrderID: "A_123", TradeID: operationTrade}, IdempotencyKey: "unsupported"}
	if _, err := c.Cancel(ctx, req); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Fatal("ignored unsupported idempotency key")
	}
	req.IdempotencyKey = ""
	query := operationStep{
		method: "alipay.trade.query", biz: `{` + tradeFields + `}`,
		response: `{"code":"10000",` + tradeFields + `,"trade_status":"WAIT_BUYER_PAY","total_amount":"1.00"}`,
	}
	cancel := operationStep{
		method: "alipay.trade.cancel", biz: `{"trade_no":"` + operationTrade + `"}`,
		response: `{"code":"10000",` + tradeFields + `,"retry_flag":"N","action":"close"}`,
	}
	expect(query, cancel)
	if got, err := c.Cancel(ctx, req); err != nil || got.Ref != req.Ref || got.Action != paykoi.CancelClosed {
		t.Fatalf("cancel after lookup: %v", err)
	}
	query.response = strings.Replace(query.response, "A_123", "B_123", 1)
	expect(query)
	if got, err := c.Cancel(ctx, req); !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.OperationUnknown {
		t.Fatal("accepted mismatched lookup")
	}
	req.Ref.OrderID = ""
	cancel.response = strings.Replace(cancel.response, operationTrade, "other", 1)
	expect(cancel)
	if got, err := c.Cancel(ctx, req); !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.OperationUnknown {
		t.Fatal("accepted mismatched trade ID")
	}
}

func TestCancelV3(t *testing.T) {
	c, app, provider := v3Client(t)
	const path = "/v3/alipay/trade/cancel"
	const biz = `{"trade_no":"` + operationTrade + `"}`
	const token = "merchant-token"
	c.authAppID, c.appAuthToken = "23456", token
	calls := 0
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		calls++
		data, err := io.ReadAll(r.Body)
		auth, sig, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "ALIPAY-SHA256withRSA "), ",sign=")
		if err != nil || calls != 1 || r.Method != http.MethodPost || r.URL.String() != sandboxHost+path || string(data) != biz ||
			r.Header.Get("Alipay-App-Auth-Token") != token || !ok || !strings.HasPrefix(auth, "app_id=12345,nonce=") ||
			sig != signText(t, app, auth+"\nPOST\n"+path+"\n"+biz+"\n"+token+"\n") {
			t.Fatal("unexpected delegated V3 cancellation request")
		}
		body := `{` + tradeFields + `,"action":"refund","retry_flag":"N","auth_app_id":"23456","gmt_refund_pay":"2026-11-01 10:15:00","refund_settlement_id":"S1"}`
		return v3Response(t, provider, http.StatusOK, body), nil
	})
	got, err := c.Cancel(t.Context(), paykoi.CancelRequest{Ref: paykoi.PaymentRef{TradeID: operationTrade}})
	if err != nil || got.State != paykoi.OperationSucceeded || got.Action != paykoi.CancelRefunded || got.Ref.OrderID != "A_123" ||
		got.Account != c.account() || got.OperationID != "" || got.UpdatedAt == nil || *got.UpdatedAt != time.Date(2026, 11, 1, 2, 15, 0, 0, time.UTC) {
		t.Fatalf("V3 cancellation: %+v, %v", got, err)
	}
}

func TestCancelV3RetryOnAPIError(t *testing.T) {
	c, _, provider := v3Client(t)
	req := paykoi.CancelRequest{Ref: paykoi.PaymentRef{TradeID: operationTrade}}
	for _, id := range []string{operationTrade, "different"} {
		c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			body := `{"code":"ACQ.SYSTEM_ERROR","trade_no":"` + id + `","retry_flag":"Y","action":"close"}`
			return v3Response(t, provider, http.StatusBadRequest, body), nil
		})
		got, err := c.Cancel(t.Context(), req)
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "ACQ.SYSTEM_ERROR" || got.RetryRequested != (id == operationTrade) ||
			got.State != paykoi.OperationUnknown || got.Action != "" || got.RawStatus != "" || got.Ref != req.Ref {
			t.Fatalf("V3 cancel error: %+v, %v", got, err)
		}
	}
}
