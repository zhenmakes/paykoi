// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

var _ paykoi.BarcodePayer = (*Client)(nil)

const barcodeMethod = "alipay.trade.pay"

var paymentCode = regexp.MustCompile(`^(2[5-9]|30)[0-9]{14,22}$`)

func barcodeParams(req paykoi.BarcodeRequest, now time.Time) (map[string]string, error) {
	if req.IdempotencyKey != "" || req.Order.ReturnURL != "" {
		return nil, fmt.Errorf("%w: barcode payment has no separate idempotency key or return URL", paykoi.ErrUnsupported)
	}
	if !paymentCode.MatchString(req.AuthCode) {
		return nil, fmt.Errorf("%w: invalid payment code", paykoi.ErrInvalidRequest)
	}
	biz, err := checkoutParams(req.Order, now)
	if err != nil {
		return nil, err
	}
	for _, field := range []struct {
		name, value string
		limit       int
	}{
		{"store_id", req.StoreID, 32},
		{"terminal_id", req.TerminalID, 32},
		{"operator_id", req.OperatorID, 28},
	} {
		if field.value == "" {
			continue
		}
		if !utf8.ValidString(field.value) || utf8.RuneCountInString(field.value) > field.limit ||
			strings.TrimSpace(field.value) != field.value || strings.IndexFunc(field.value, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("%w: invalid %s", paykoi.ErrInvalidRequest, field.name)
		}
		biz[field.name] = field.value
	}
	for _, value := range biz {
		if strings.Contains(value, req.AuthCode) {
			return nil, fmt.Errorf("%w: payment code in order data", paykoi.ErrInvalidRequest)
		}
	}
	if containsCredential(req.Order.NotifyURL, req.AuthCode) {
		return nil, fmt.Errorf("%w: payment code in notification URL", paykoi.ErrInvalidRequest)
	}
	biz["product_code"] = "FACE_TO_FACE_PAYMENT"
	biz["scene"] = "bar_code"
	biz["auth_code"] = req.AuthCode
	return biz, nil
}

type barcodeResponse struct {
	transaction
	Code             string `json:"code"`
	PayTime          string `json:"gmt_payment"`
	AdditionalStatus string `json:"additional_status"`
	AsyncMode        string `json:"async_payment_mode"`
	AsyncApplyStatus string `json:"async_pay_apply_status"`
}

// Asynchronous acceptance is a different product and is not proof of
// collection. This adapter only submits synchronous face-to-face payments.
func (r barcodeResponse) synchronous() bool {
	return r.AdditionalStatus == "" && r.AsyncApplyStatus == "" &&
		(r.AsyncMode == "" || r.AsyncMode == "SYNC_DIRECT_PAY")
}

// PayBarcode submits a customer-presented code exactly once. On V2, code
// 10003 means the buyer must confirm payment. For pending or uncertain
// results, look up the original order. Never resubmit the payment code.
func (c *Client) PayBarcode(ctx context.Context, req paykoi.BarcodeRequest) (paykoi.PaymentSnapshot, error) {
	unknown := paykoi.PaymentSnapshot{Account: c.account(), State: paykoi.PaymentUnknown}
	biz, err := barcodeParams(req, time.Now())
	if err != nil {
		return unknown, err
	}
	unknown.Ref.OrderID = req.Order.OrderID
	var response barcodeResponse
	callErr := c.callWithNotify(ctx, barcodeMethod, biz, req.Order.NotifyURL, &response)
	if callErr != nil {
		var apiErr *APIError
		if c.protocol != V2 || !errors.As(callErr, &apiErr) || apiErr.Code != "10003" {
			return unknown, callErr
		}
	}
	if !response.synchronous() || strings.Contains(response.TradeID, req.AuthCode) ||
		(c.appAuthToken != "" && strings.Contains(response.TradeID, c.appAuthToken)) {
		return unknown, paykoi.ErrInvalidResponse
	}
	if callErr != nil {
		return response.pending(unknown, req.Order.Amount)
	}
	ref, err := matchPayment(unknown.Ref, response.OrderID, response.TradeID)
	if err != nil {
		return unknown, err
	}
	amount, err := response.amount()
	if err != nil || amount != req.Order.Amount {
		return unknown, fmt.Errorf("%w: barcode amount or currency mismatch", paykoi.ErrInvalidResponse)
	}
	when, err := parseTime(response.PayTime)
	if err != nil || when == nil ||
		(response.Status != "" && response.Status != "TRADE_SUCCESS" && response.Status != "TRADE_FINISHED") {
		return unknown, fmt.Errorf("%w: unconfirmed barcode payment", paykoi.ErrInvalidResponse)
	}
	return paykoi.PaymentSnapshot{
		Account: unknown.Account, Ref: ref, State: paykoi.PaymentPaid, RawStatus: response.Code,
		Amount: amount, Captured: &amount, PaidAt: when,
	}, nil
}

// A pending response can omit trade identifiers and amount. Check any
// supplied values before exposing a reference for subsequent lookups.
func (r barcodeResponse) pending(unknown paykoi.PaymentSnapshot, expected paykoi.Amount) (paykoi.PaymentSnapshot, error) {
	if (r.OrderID != "" && r.OrderID != unknown.Ref.OrderID) ||
		(r.TradeID != "" && !tradeIDPattern.MatchString(r.TradeID)) ||
		(r.Status != "" && r.Status != "WAIT_BUYER_PAY") || r.PayTime != "" ||
		(r.Currency != "" && r.Currency != paykoi.CNY) {
		return unknown, paykoi.ErrInvalidResponse
	}
	pending := unknown
	if r.Total != "" {
		amount, err := r.amount()
		if err != nil || amount != expected {
			return unknown, paykoi.ErrInvalidResponse
		}
		pending.Amount = amount
	}
	pending.State, pending.RawStatus, pending.Ref.TradeID = paykoi.PaymentPending, r.Code, r.TradeID
	return pending, nil
}
