// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"errors"
	"fmt"

	"github.com/zhenmakes/paykoi"
)

var _ paykoi.Canceler = (*Client)(nil)

// Cancel is for a payment that timed out or remains uncertain after a lookup.
// It can close an unpaid trade or refund a payment that completed in the
// meantime. Use Refund for a known payment. Reconcile unknown outcomes before
// retrying. RetryRequested is advisory and never triggers an automatic retry.
func (c *Client) Cancel(ctx context.Context, req paykoi.CancelRequest) (paykoi.CancelResult, error) {
	result := paykoi.CancelResult{OperationResult: paykoi.OperationResult{
		Account: c.account(), Ref: req.Ref, State: paykoi.OperationUnknown,
	}}
	if req.IdempotencyKey != "" {
		return result, fmt.Errorf("%w: Alipay cancel has no idempotency key", paykoi.ErrUnsupported)
	}
	biz, err := paymentParams(req.Ref)
	if err != nil {
		return result, err
	}
	if err := c.checkWriteRef(ctx, req.Ref, biz); err != nil {
		return result, err
	}
	var response struct {
		OrderID      string `json:"out_trade_no"`
		TradeID      string `json:"trade_no"`
		Action       string `json:"action"`
		Retry        string `json:"retry_flag"`
		RefundTime   string `json:"gmt_refund_pay"`
		SettlementID string `json:"refund_settlement_id"`
	}
	if err := c.call(ctx, "alipay.trade.cancel", biz, &response); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && response.Retry == "Y" {
			result.RetryRequested = matchesCancelError(req.Ref, response.OrderID, response.TradeID)
		}
		return result, err
	}
	if response.Retry != "N" && response.Retry != "Y" {
		return result, fmt.Errorf("%w: invalid cancellation retry flag", paykoi.ErrInvalidResponse)
	}
	// When Alipay cannot find a trade it can return just the merchant order
	// number and retry flag. This does not confirm a closure or a refund.
	if response.TradeID == "" && response.Action == "" && response.OrderID != "" && response.OrderID == req.Ref.OrderID {
		result.RetryRequested = response.Retry == "Y"
		return result, nil
	}
	ref, err := matchPayment(req.Ref, response.OrderID, response.TradeID)
	if err != nil {
		return result, err
	}
	if response.Action == string(paykoi.CancelClosed) && (response.RefundTime != "" || response.SettlementID != "") {
		return result, fmt.Errorf("%w: conflicting cancellation and refund fields", paykoi.ErrInvalidResponse)
	}
	when, err := parseTime(response.RefundTime)
	if err != nil {
		return result, err
	}
	result.Ref, result.RawStatus, result.RetryRequested = ref, response.Action, response.Retry == "Y"
	if result.RetryRequested {
		return result, nil
	}
	switch action := paykoi.CancelAction(response.Action); action {
	case paykoi.CancelClosed, paykoi.CancelRefunded:
		result.State, result.Action, result.UpdatedAt = paykoi.OperationSucceeded, action, when
	}
	return result, nil
}

// Signed API errors can omit both identifiers. If any are present, require
// a match to the request before surfacing a retry hint.
func matchesCancelError(ref paykoi.PaymentRef, order, trade string) bool {
	switch {
	case order == "" && trade == "":
		return true
	case trade == "":
		return order == ref.OrderID
	case order == "":
		return trade == ref.TradeID
	default:
		_, err := matchPayment(ref, order, trade)
		return err == nil
	}
}
