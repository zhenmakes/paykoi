// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func TestRefund(t *testing.T) {
	c, expect := operationClient(t)
	req := paykoi.RefundRequest{
		Ref:            paykoi.RefundRef{Payment: paykoi.PaymentRef{OrderID: "A_123"}, RequestID: "R2"},
		Amount:         paykoi.Amount{Minor: 2001, Currency: paykoi.CNY},
		OriginalAmount: &paykoi.Amount{Minor: 10000, Currency: paykoi.CNY}, Reason: "部分退款 + 1",
	}
	step := operationStep{
		method: "alipay.trade.refund",
		biz:    `{"out_request_no":"R2","out_trade_no":"A_123","refund_amount":"20.01","refund_reason":"部分退款 + 1"}`,
	}
	const prefix = `{"code":"10000",` + tradeFields + `,`
	for _, tc := range []struct {
		fields, raw string
		state       paykoi.OperationState
		total       int64
	}{
		{`"fund_change":"Y","refund_fee":"50.01"`, "Y", paykoi.OperationSucceeded, 5001},
		{`"fund_change":"N","refund_fee":50.01`, "N", paykoi.OperationUnknown, 5001},
		{`"refund_fee":"0.00"`, "", paykoi.OperationUnknown, 0},
		{`"fund_change":"X","refund_fee":"50.01"`, "X", paykoi.OperationUnknown, 5001},
	} {
		step.response = prefix + tc.fields + `}`
		expect(step)
		got, err := c.Refund(t.Context(), req)
		if err != nil || got.State != tc.state || got.RawStatus != tc.raw || got.Amount != nil ||
			got.RefundedTotal == nil || *got.RefundedTotal != (paykoi.Amount{Minor: tc.total, Currency: paykoi.CNY}) ||
			got.Ref.Payment.TradeID != operationTrade || got.Ref.RequestID != "R2" || got.Ref.RefundID != "" || got.Account != c.account() {
			t.Fatalf("refund %q = %+v, %v", tc.raw, got, err)
		}
	}
	for _, fields := range []string{
		`"fund_change":"Y"`, `"fund_change":"Y","refund_fee":"19.00"`, `"refund_fee":"100.01"`,
		`"refund_fee":50.011`, `"refund_fee":"50.01","refund_currency":"USD"`,
		`"refund_fee":"50.01","out_request_no":"R1"`, `"refund_fee":"50.01","gmt_refund_pay":"bad"`,
		`"refund_fee":"50.01","app_id":"other"`,
	} {
		step.response = prefix + fields + `}`
		expect(step)
		got, err := c.Refund(t.Context(), req)
		if !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.OperationUnknown || got.RefundedTotal != nil {
			t.Errorf("accepted invalid refund response %s: %+v, %v", fields, got, err)
		}
	}
	step.tamper = true
	step.response = prefix + `"fund_change":"Y","refund_fee":"50.01"}`
	expect(step)
	if got, err := c.Refund(t.Context(), req); !errors.Is(err, paykoi.ErrInvalidSignature) || got.State != paykoi.OperationUnknown {
		t.Error("accepted tampered refund")
	}
}

func TestLookupRefund(t *testing.T) {
	c, expect := operationClient(t)
	ref := paykoi.RefundRef{Payment: paykoi.PaymentRef{TradeID: operationTrade}, RequestID: "R2"}
	const prefix = `{"code":"10000",` + tradeFields + `,"out_request_no":"R2"`
	step := operationStep{
		method:   "alipay.trade.fastpay.refund.query",
		biz:      `{"out_request_no":"R2","trade_no":"` + operationTrade + `"}`,
		response: prefix + `,"total_amount":"100.00","refund_amount":20.01,"refund_status":"REFUND_SUCCESS","gmt_refund_pay":"2026-10-12 09:20:30"}`,
	}
	expect(step)
	got, err := c.LookupRefund(t.Context(), ref)
	if err != nil || got.State != paykoi.OperationSucceeded || got.RawStatus != "REFUND_SUCCESS" ||
		got.Amount == nil || *got.Amount != (paykoi.Amount{Minor: 2001, Currency: paykoi.CNY}) || got.RefundedTotal != nil ||
		got.Ref.Payment.OrderID != "A_123" || got.Ref.RequestID != "R2" || got.Account != c.account() ||
		got.SucceededAt == nil || *got.SucceededAt != time.Date(2026, 10, 12, 1, 20, 30, 0, time.UTC) {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
	for response, raw := range map[string]string{
		`{"code":"10000"}`:                       "",
		prefix + `}`:                             "",
		prefix + `,"refund_status":"NEW_STATE"}`: "NEW_STATE",
	} {
		step.response = response
		expect(step)
		got, err := c.LookupRefund(t.Context(), ref)
		if err != nil || got.State != paykoi.OperationUnknown || got.RawStatus != raw || got.SucceededAt != nil {
			t.Errorf("expected unresolved refund: %+v, %v", got, err)
		}
	}
	for _, response := range []string{
		strings.Replace(prefix, "R2", "R1", 1) + `}`,
		strings.Replace(prefix, operationTrade, "2014112611001004680073956708", 1) + `}`,
		`{"code":"10000",` + tradeFields + `,"refund_status":"REFUND_SUCCESS"}`,
		prefix + `,"refund_amount":"20.001"}`, prefix + `,"refund_amount":"0.00"}`,
		prefix + `,"refund_amount":20,"total_amount":"19.99"}`, prefix + `,"trans_currency":"USD"}`,
		prefix + `,"seller_id":"other"}`, prefix + `,"gmt_refund_pay":"bad"}`,
	} {
		step.response = response
		expect(step)
		got, err := c.LookupRefund(t.Context(), ref)
		if !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.OperationUnknown || got.Amount != nil {
			t.Errorf("accepted invalid lookup %s: %+v, %v", response, got, err)
		}
	}
	step.tamper = true
	step.response = prefix + `,"refund_status":"REFUND_SUCCESS","refund_amount":"20.01"}`
	expect(step)
	if _, err := c.LookupRefund(t.Context(), ref); !errors.Is(err, paykoi.ErrInvalidSignature) {
		t.Error("accepted tampered refund lookup")
	}
	step.err = context.DeadlineExceeded
	expect(step)
	if got, err := c.LookupRefund(t.Context(), ref); !errors.Is(err, context.DeadlineExceeded) || got.State != paykoi.OperationUnknown {
		t.Error("expected unresolved refund on timeout")
	}
}

func TestRefundValidation(t *testing.T) {
	c, _ := operationClient(t) // Any HTTP request fails this test.
	req := paykoi.RefundRequest{
		Ref:    paykoi.RefundRef{Payment: paykoi.PaymentRef{OrderID: "A_123", TradeID: operationTrade}, RequestID: "R1"},
		Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY},
	}
	for _, tc := range []struct {
		ref paykoi.RefundRef
		err error
	}{
		{paykoi.RefundRef{RequestID: "R1"}, paykoi.ErrInvalidRequest},
		{paykoi.RefundRef{Payment: req.Ref.Payment}, paykoi.ErrInvalidRequest},
		{paykoi.RefundRef{Payment: req.Ref.Payment, RequestID: " R1"}, paykoi.ErrInvalidRequest},
		{paykoi.RefundRef{Payment: req.Ref.Payment, RequestID: strings.Repeat("a", 65)}, paykoi.ErrInvalidRequest},
		{paykoi.RefundRef{Payment: req.Ref.Payment, RequestID: "R1", RefundID: "1"}, paykoi.ErrUnsupported},
		{paykoi.RefundRef{Payment: req.Ref.Payment, RequestID: "R1", CaptureID: "1"}, paykoi.ErrUnsupported},
	} {
		invalid := req
		invalid.Ref = tc.ref
		if _, err := c.Refund(t.Context(), invalid); !errors.Is(err, tc.err) {
			t.Errorf("refund reference: %v", err)
		}
		if _, err := c.LookupRefund(t.Context(), tc.ref); !errors.Is(err, tc.err) {
			t.Errorf("lookup reference: %v", err)
		}
	}
	for _, edit := range []func(*paykoi.RefundRequest){
		func(r *paykoi.RefundRequest) { r.Amount.Currency = "USD" },
		func(r *paykoi.RefundRequest) { r.Amount.Minor = 0 },
		func(r *paykoi.RefundRequest) { r.Amount.Minor = maxFen + 1 },
		func(r *paykoi.RefundRequest) { r.OriginalAmount = &paykoi.Amount{Minor: 99, Currency: paykoi.CNY} },
		func(r *paykoi.RefundRequest) { r.Reason = strings.Repeat("退", 257) },
		func(r *paykoi.RefundRequest) { r.Reason = "invalid\n" },
	} {
		invalid := req
		edit(&invalid)
		if _, err := c.Refund(t.Context(), invalid); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("accepted invalid refund")
		}
	}
	for _, edit := range []func(*paykoi.RefundRequest){
		func(r *paykoi.RefundRequest) { r.IdempotencyKey = "other-key" },
		func(r *paykoi.RefundRequest) { r.NotifyURL = "https://example.org/refund" },
	} {
		invalid := req
		edit(&invalid)
		if _, err := c.Refund(t.Context(), invalid); !errors.Is(err, paykoi.ErrUnsupported) {
			t.Error("ignored unsupported refund option")
		}
	}
}

func TestRefundRetryAfterTimeout(t *testing.T) {
	c, expect := operationClient(t)
	req := paykoi.RefundRequest{
		Ref:    paykoi.RefundRef{Payment: paykoi.PaymentRef{OrderID: "A_123"}, RequestID: "R1"},
		Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY},
	}
	retry := operationStep{
		method:   "alipay.trade.refund",
		biz:      `{"out_request_no":"R1","out_trade_no":"A_123","refund_amount":"1.00"}`,
		response: `{"code":"10000",` + tradeFields + `,"fund_change":"N","refund_fee":"1.00"}`,
	}
	timeout := retry
	timeout.err = context.DeadlineExceeded
	query := operationStep{
		method:   "alipay.trade.fastpay.refund.query",
		biz:      `{"out_request_no":"R1","out_trade_no":"A_123"}`,
		response: `{"code":"10000",` + tradeFields + `,"out_request_no":"R1","refund_status":"REFUND_SUCCESS","refund_amount":"1.00"}`,
	}
	expect(timeout, retry, query)
	first, err := c.Refund(t.Context(), req)
	if !errors.Is(err, context.DeadlineExceeded) || first.Ref != req.Ref || first.State != paykoi.OperationUnknown {
		t.Fatal("timeout should retain the request ID for reconciliation")
	}
	second, err := c.Refund(t.Context(), req)
	if err != nil || second.Ref.RequestID != first.Ref.RequestID || second.State != paykoi.OperationUnknown || second.Amount != nil {
		t.Fatalf("replayed refund = %+v, %v", second, err)
	}
	got, err := c.LookupRefund(t.Context(), first.Ref)
	if err != nil || got.State != paykoi.OperationSucceeded || got.Amount == nil || *got.Amount != req.Amount {
		t.Fatalf("reconciliation = %+v, %v", got, err)
	}
}
