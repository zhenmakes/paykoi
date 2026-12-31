// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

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
	scannedCode = "2500000000000000"
	barcodeBiz  = `{"auth_code":"` + scannedCode + `","out_trade_no":"A_123","product_code":"FACE_TO_FACE_PAYMENT","scene":"bar_code","subject":"Tea","total_amount":"10.01"}`
	paidFields  = tradeFields + `,"total_amount":"10.01","gmt_payment":"2026-07-09 10:15:20"`
)

func scannedOrder() paykoi.BarcodeRequest {
	return paykoi.BarcodeRequest{
		Order:    paykoi.CreateRequest{OrderID: "A_123", Subject: "Tea", Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 1001}},
		AuthCode: scannedCode,
	}
}

func TestBarcodePayment(t *testing.T) {
	c, expect := operationClient(t)
	req := scannedOrder()
	expect(operationStep{method: "alipay.trade.pay", biz: barcodeBiz,
		response: `{"code":"10000",` + paidFields + `,"async_payment_mode":"SYNC_DIRECT_PAY","buyer_pay_amount":"9.00","receipt_amount":"9.95"}`})
	got, err := c.PayBarcode(t.Context(), req)
	if err != nil || got.State != paykoi.PaymentPaid || got.RawStatus != "10000" || got.Account != c.account() ||
		got.Ref != (paykoi.PaymentRef{OrderID: "A_123", TradeID: operationTrade}) || got.Amount != req.Order.Amount ||
		got.Captured == nil || *got.Captured != req.Order.Amount || got.PaidAt == nil ||
		got.PaidAt.Format(time.RFC3339) != "2026-07-09T02:15:20Z" || got.SellerReceivedAt != nil {
		t.Fatalf("unexpected sale: %+v, %v", got, err)
	}
}

func TestBarcodeAwaitBuyerWithoutTradeID(t *testing.T) {
	c, expect := operationClient(t)
	req := scannedOrder()
	step := operationStep{method: "alipay.trade.pay", biz: barcodeBiz, response: `{"code":"10003"}`}
	expect(step)
	got, err := c.PayBarcode(t.Context(), req)
	if err != nil || got.State != paykoi.PaymentPending || got.Amount != (paykoi.Amount{}) ||
		got.Ref != (paykoi.PaymentRef{OrderID: "A_123"}) || got.Captured != nil || got.PaidAt != nil {
		t.Fatalf("incomplete pending response: %+v, %v", got, err)
	}
}

func TestBarcodeAwaitBuyerThenLookup(t *testing.T) {
	c, expect := operationClient(t)
	req := scannedOrder()
	step := operationStep{method: "alipay.trade.pay", biz: barcodeBiz,
		response: `{"code":"10003",` + tradeFields + `,"total_amount":10.01,"trade_status":"WAIT_BUYER_PAY"}`}
	expect(step, operationStep{method: "alipay.trade.query", biz: `{` + tradeFields + `}`,
		response: `{"code":"10000",` + tradeFields + `,"total_amount":"10.01","trade_status":"TRADE_SUCCESS"}`})
	got, err := c.PayBarcode(t.Context(), req)
	if err != nil || got.State != paykoi.PaymentPending || got.Account != c.account() || got.RawStatus != "10003" ||
		got.Amount != req.Order.Amount || got.Ref.TradeID != operationTrade || got.Captured != nil || got.PaidAt != nil {
		t.Fatalf("pending: %+v, %v", got, err)
	}
	paid, err := c.Lookup(t.Context(), got.Ref)
	if err != nil || paid.State != paykoi.PaymentPaid || paid.Ref != got.Ref || paid.Amount != req.Order.Amount {
		t.Fatalf("lookup: %+v, %v", paid, err)
	}
}

func TestBarcodeTimeoutThenExplicitReversal(t *testing.T) {
	c, expect := operationClient(t)
	req := scannedOrder()
	expect(operationStep{method: "alipay.trade.pay", biz: barcodeBiz, err: context.DeadlineExceeded})
	unknown, err := c.PayBarcode(t.Context(), req)
	if !errors.Is(err, context.DeadlineExceeded) || unknown.State != paykoi.PaymentUnknown || unknown.Ref.OrderID != req.Order.OrderID {
		t.Fatal("lost the original payment after timeout")
	}
	const order = `{"out_trade_no":"A_123"}`
	expect(operationStep{method: "alipay.trade.query", biz: order,
		response: `{"code":"10000","out_trade_no":"A_123","trade_status":"WAIT_BUYER_PAY","total_amount":"10.01"}`})
	waiting, err := c.Lookup(t.Context(), unknown.Ref)
	if err != nil || waiting.State != paykoi.PaymentPending || waiting.Amount != req.Order.Amount || waiting.Ref != unknown.Ref {
		t.Fatal("cannot verify pending order")
	}
	// The merchant elects to reverse. Payment completes between the two calls.
	expect(operationStep{method: "alipay.trade.cancel", biz: order,
		response: `{"code":"10000",` + tradeFields + `,"retry_flag":"N","action":"refund"}`})
	reversal, err := c.Cancel(t.Context(), paykoi.CancelRequest{Ref: waiting.Ref})
	if err != nil || reversal.State != paykoi.OperationSucceeded || reversal.Action != paykoi.CancelRefunded ||
		reversal.Ref.TradeID != operationTrade || reversal.Ref.OrderID != req.Order.OrderID {
		t.Fatalf("unexpected reversal: %+v, %v", reversal, err)
	}
}

func TestBarcodeUncertain(t *testing.T) {
	c, expect := operationClient(t)
	req := scannedOrder()
	step := operationStep{method: "alipay.trade.pay", biz: barcodeBiz}
	unknown := paykoi.PaymentSnapshot{Account: c.account(), Ref: paykoi.PaymentRef{OrderID: "A_123"}, State: paykoi.PaymentUnknown}
	check := func(want error) {
		t.Helper()
		expect(step)
		got, err := c.PayBarcode(t.Context(), req)
		if !errors.Is(err, want) || got != unknown || strings.Contains(fmt.Sprint(got, err), scannedCode) {
			t.Fatal("invalid response or transport error must not confirm payment or expose the code")
		}
	}
	for _, body := range []string{
		`"code":"10000",` + tradeFields + `,"total_amount":"10.01"`,
		`"code":"10000",` + strings.Replace(paidFields, "10:15:20", "25:15:20", 1),
		`"code":"10000",` + strings.Replace(paidFields, "10.01", "10.02", 1),
		`"code":"10000",` + strings.Replace(paidFields, "A_123", "B_123", 1),
		`"code":"10000",` + strings.Replace(paidFields, operationTrade, "", 1),
		`"code":"10000",` + strings.Replace(paidFields, operationTrade, scannedCode, 1),
		`"code":"10000",` + paidFields + `,"trans_currency":"USD"`,
		`"code":"10000",` + paidFields + `,"trade_status":"WAIT_BUYER_PAY"`,
		`"code":"10000",` + paidFields + `,"trade_status":"WAIT_BUYER_PAY","trade_ſtatus":"TRADE_SUCCESS"`,
		`"code":"10000",` + paidFields + `,"additional_status":"SELLER_NOT_RECEIVED"`,
		`"code":"10000",` + paidFields + `,"async_payment_mode":"ASYNC_DELAY_PAY"`,
		`"code":"10000",` + paidFields + `,"async_pay_apply_status":"S"`,
		`"code":"10003","out_trade_no":"B_123"`,
		`"code":"10003","trade_no":"!invalid"`,
		`"code":"10003","total_amount":"10.00"`,
		`"code":"10003","trans_currency":"USD"`,
		`"code":"10003","trade_status":"TRADE_SUCCESS"`,
		`"code":"10003","async_payment_mode":"ASYNC_REALTIME_PAY"`,
		`"code":"10003","async_pay_apply_status":"S"`,
		`"code":"10003",` + paidFields,
		`"code":"10003","app_id":"other"`,
		`"code":"40004","sub_code":"echo.` + scannedCode + `"`,
	} {
		step.response = "{" + body + "}"
		check(paykoi.ErrInvalidResponse)
	}
	step.response, step.tamper = `{"code":"10003"}`, true
	check(paykoi.ErrInvalidSignature)
	step.err = fmt.Errorf("body: %s", scannedCode)
	check(paykoi.ErrInvalidResponse)
	step.err = fmt.Errorf("body: %s %w", scannedCode, context.DeadlineExceeded)
	check(context.DeadlineExceeded)
	for _, tc := range []struct{ code, sub string }{
		{"20000", "ACQ.SYSTEM_ERROR"}, {"40004", "ACQ.TRADE_HAS_SUCCESS"}, {"40004", "ACQ.PAYMENT_AUTH_CODE_INVALID"},
	} {
		expect(operationStep{method: step.method, biz: step.biz, response: `{"code":"` + tc.code + `","sub_code":"` + tc.sub + `","sub_msg":"` + scannedCode + `"}`})
		got, err := c.PayBarcode(t.Context(), req)
		var apiErr *APIError
		if got != unknown || !errors.As(err, &apiErr) || apiErr.Code != tc.code || apiErr.SubCode != tc.sub || strings.Contains(err.Error(), scannedCode) {
			t.Fatal("expected only an authenticated API error and original order reference")
		}
	}
}

func TestBarcodeValidation(t *testing.T) {
	c, _ := operationClient(t)
	req := scannedOrder()
	encoded, err := json.Marshal(req)
	if err != nil || strings.Contains(fmt.Sprintf("%s %v %+v %#v", encoded, req, req, &req), scannedCode) {
		t.Fatal("request exposed the payment code")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.PayBarcode(ctx, req); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, code := range []string{"", "250000000000000", "2400000000000000", "3100000000000000", "250000000000000A", "2500000000000000 ", "30" + strings.Repeat("9", 23)} {
		req.AuthCode = code
		if _, err := c.PayBarcode(t.Context(), req); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatal("accepted an invalid code")
		}
	}
	for _, edit := range []func(*paykoi.BarcodeRequest){
		func(r *paykoi.BarcodeRequest) { r.Order.Amount.Currency = "USD" },
		func(r *paykoi.BarcodeRequest) { r.Order.Amount.Minor = 0 },
		func(r *paykoi.BarcodeRequest) { r.Order.ExpiresAt = time.Now() },
		func(r *paykoi.BarcodeRequest) { r.Order.OrderID = scannedCode },
		func(r *paykoi.BarcodeRequest) { r.Order.NotifyURL = "https://example.com/" + scannedCode },
		func(r *paykoi.BarcodeRequest) { r.StoreID = strings.Repeat("1", 33) },
		func(r *paykoi.BarcodeRequest) { r.TerminalID = "ab\rc" },
		func(r *paykoi.BarcodeRequest) { r.OperatorID = strings.Repeat("x", 29) },
	} {
		req = scannedOrder()
		edit(&req)
		if got, err := c.PayBarcode(t.Context(), req); !errors.Is(err, paykoi.ErrInvalidRequest) || strings.Contains(fmt.Sprint(got, err), scannedCode) {
			t.Fatal("invalid or unsafe parameters")
		}
	}
	req = scannedOrder()
	req.Order.ReturnURL = "https://example.com"
	if _, err = c.PayBarcode(t.Context(), req); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Fatal(err)
	}
	req.Order.ReturnURL, req.IdempotencyKey = "", "separate-key"
	if _, err = c.PayBarcode(t.Context(), req); !errors.Is(err, paykoi.ErrUnsupported) {
		t.Fatal(err)
	}
}

func TestBarcodeV3(t *testing.T) {
	c, _, provider := v3Client(t)
	req := scannedOrder()
	req.AuthCode = "30" + strings.Repeat("9", 22)
	req.Order.NotifyURL = "https://example.com/notify"
	req.Order.ExpiresAt = time.Now().Add(5 * time.Minute)
	for _, tc := range []struct {
		status int
		body   string
		state  paykoi.PaymentState
	}{
		{200, `{` + paidFields + `}`, paykoi.PaymentPaid},
		{202, `{` + paidFields + `}`, paykoi.PaymentUnknown},
		{200, `{"code":"10000",` + paidFields + `}`, paykoi.PaymentUnknown},
		{400, `{"code":"ACQ.PAYMENT_AUTH_CODE_INVALID"}`, paykoi.PaymentUnknown},
		{500, `{"code":"ACQ.SYSTEM_ERROR"}`, paykoi.PaymentUnknown},
	} {
		calls := 0
		c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			calls++
			data, err := io.ReadAll(r.Body)
			var body map[string]string
			if err != nil || json.Unmarshal(data, &body) != nil || body["auth_code"] != req.AuthCode || body["notify_url"] != req.Order.NotifyURL ||
				body["time_expire"] != req.Order.ExpiresAt.In(chinaTime).Format(time.DateTime) {
				t.Fatal("incorrect V3 request")
			}
			return v3Response(t, provider, tc.status, tc.body), nil
		})
		got, err := c.PayBarcode(t.Context(), req)
		if calls != 1 || got.State != tc.state || (err == nil) != (tc.state == paykoi.PaymentPaid) {
			t.Fatalf("unexpected V3 result: %+v, %v", got, err)
		}
	}
}
