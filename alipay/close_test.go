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

const (
	operationTrade = "2014112611001004680073956707"
	tradeFields    = `"out_trade_no":"A_123","trade_no":"` + operationTrade + `"`
)

// A scripted transport checks every signed POST and rejects extra requests.
type operationStep struct {
	method, biz, response string
	tamper                bool
	err                   error
}

func operationClient(t *testing.T) (*Client, func(...operationStep)) {
	t.Helper()
	c, app, provider := testClient(t)
	var queue []operationStep
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if len(queue) == 0 {
			t.Fatal("unexpected request")
		}
		step := queue[0]
		queue = queue[1:]
		if r.Method != http.MethodPost || r.URL.String() != SandboxGateway || r.ParseForm() != nil {
			t.Fatal("expected form POST to sandbox")
		}
		checkRequest(t, r.PostForm, app, step.method, "")
		if biz := r.PostForm.Get("biz_content"); biz != step.biz {
			t.Fatalf("unexpected %s parameters: %s", step.method, biz)
		}
		if step.err != nil {
			return nil, step.err
		}
		sig := signText(t, provider, step.response)
		if step.tamper {
			step.response = strings.Replace(step.response, "{", "{ ", 1)
		}
		key := strings.ReplaceAll(step.method, ".", "_") + "_response"
		body := `{"` + key + `":` + step.response + `,"sign":"` + sig + `"}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	t.Cleanup(func() {
		if len(queue) != 0 {
			t.Errorf("%d expected posts not sent", len(queue))
		}
	})
	return c, func(steps ...operationStep) { queue = append(queue, steps...) }
}

func TestClose(t *testing.T) {
	c, expect := operationClient(t)
	req := paykoi.CloseRequest{Ref: paykoi.PaymentRef{OrderID: "A_123"}}
	step := operationStep{method: "alipay.trade.close", biz: `{"out_trade_no":"A_123"}`, response: `{"code":"10000",` + tradeFields + `}`}
	expect(step)
	got, err := c.Close(t.Context(), req)
	want := paykoi.OperationResult{
		Account: c.account(), Ref: paykoi.PaymentRef{OrderID: "A_123", TradeID: operationTrade},
		State: paykoi.OperationSucceeded, RawStatus: "10000",
	}
	if err != nil || got != want {
		t.Fatalf("close = %+v, %v", got, err)
	}
	for _, tc := range []struct {
		response string
		tamper   bool
		err      error
	}{
		{step.response, true, paykoi.ErrInvalidSignature},
		{strings.Replace(step.response, "A_123", "B_123", 1), false, paykoi.ErrInvalidResponse},
		{`{"code":"10000","out_trade_no":"A_123"}`, false, paykoi.ErrInvalidResponse},
		{`{"code":"10000","seller_id":"other",` + tradeFields + `}`, false, paykoi.ErrInvalidResponse},
	} {
		step.response, step.tamper = tc.response, tc.tamper
		expect(step)
		if got, err = c.Close(t.Context(), req); !errors.Is(err, tc.err) || got.State != paykoi.OperationUnknown {
			t.Errorf("close: expected unknown and %v, got %+v, %v", tc.err, got, err)
		}
	}
	step.response = `{"code":"40004","sub_code":"ACQ.TRADE_STATUS_ERROR"}`
	expect(step)
	got, err = c.Close(t.Context(), req)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.SubCode != "ACQ.TRADE_STATUS_ERROR" || got.State != paykoi.OperationUnknown {
		t.Error("expected signed API error, without automatic refund")
	}
	step.err = context.DeadlineExceeded
	expect(step)
	if got, err = c.Close(t.Context(), req); !errors.Is(err, context.DeadlineExceeded) || got.State != paykoi.OperationUnknown {
		t.Error("expected unresolved close on timeout")
	}
	if _, err = c.Close(t.Context(), paykoi.CloseRequest{}); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Error("accepted missing trade reference")
	}
	req.IdempotencyKey = "unsupported"
	if _, err = c.Close(t.Context(), req); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Error("ignored unsupported idempotency key")
	}
}

func TestCheckTradeBeforeWriting(t *testing.T) {
	c, expect := operationClient(t)
	ref := paykoi.PaymentRef{OrderID: "A_123", TradeID: operationTrade}
	query := operationStep{
		method: "alipay.trade.query", biz: `{` + tradeFields + `}`,
		response: `{"code":"10000","total_amount":"100.00","trade_status":"WAIT_BUYER_PAY",` + tradeFields + `}`,
	}
	expect(query, operationStep{
		method: "alipay.trade.close", biz: `{"trade_no":"` + operationTrade + `"}`,
		response: `{"code":"10000",` + tradeFields + `}`,
	})
	if got, err := c.Close(t.Context(), paykoi.CloseRequest{Ref: ref}); err != nil || got.Ref != ref {
		t.Fatalf("close after lookup: %v", err)
	}
	query.response = strings.Replace(query.response, "A_123", "B_123", 1)
	expect(query, query)
	if _, err := c.Close(t.Context(), paykoi.CloseRequest{Ref: ref}); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("accepted conflicting identifiers for close")
	}
	req := paykoi.RefundRequest{
		Ref: paykoi.RefundRef{Payment: ref, RequestID: "R1"}, Amount: paykoi.Amount{Minor: 1, Currency: paykoi.CNY},
	}
	if _, err := c.Refund(t.Context(), req); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("accepted conflicting identifiers for refund")
	}
}
