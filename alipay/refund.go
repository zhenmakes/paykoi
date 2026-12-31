// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

var (
	_ paykoi.Refunder     = (*Client)(nil)
	_ paykoi.RefundLookup = (*Client)(nil)
)

func validRefundRequestID(id string) bool {
	return id != "" && strings.TrimSpace(id) == id && utf8.ValidString(id) &&
		utf8.RuneCountInString(id) <= 64 && strings.IndexFunc(id, unicode.IsControl) < 0
}

func refundParams(ref paykoi.RefundRef) (map[string]string, error) {
	if ref.CaptureID != "" || ref.RefundID != "" {
		return nil, fmt.Errorf("%w: Alipay refunds use the original trade and request ID", paykoi.ErrUnsupported)
	}
	if !validRefundRequestID(ref.RequestID) {
		return nil, fmt.Errorf("%w: invalid refund request ID", paykoi.ErrInvalidRequest)
	}
	biz, err := paymentParams(ref.Payment)
	if err != nil {
		return nil, err
	}
	biz["out_request_no"] = ref.RequestID
	return biz, nil
}

// Refund submits a whole or partial CNY refund. Reuse the same RequestID and
// parameters for retries. OriginalAmount, if supplied, is a local upper bound.
// Alipay reports the cumulative refund_fee here. Use LookupRefund for the
// individual amount and to resolve an unknown outcome.
func (c *Client) Refund(ctx context.Context, req paykoi.RefundRequest) (paykoi.Refund, error) {
	result := paykoi.Refund{Account: c.account(), Ref: req.Ref, State: paykoi.OperationUnknown}
	if req.NotifyURL != "" || req.IdempotencyKey != "" {
		return result, fmt.Errorf("%w: separate refund notification URL or idempotency key", paykoi.ErrUnsupported)
	}
	biz, err := refundParams(req.Ref)
	if err != nil {
		return result, err
	}
	if req.Amount.Currency != paykoi.CNY || req.Amount.Minor < 1 || req.Amount.Minor > maxFen {
		return result, fmt.Errorf("%w: invalid CNY refund amount", paykoi.ErrInvalidRequest)
	}
	if a := req.OriginalAmount; a != nil && (a.Currency != paykoi.CNY || a.Minor < req.Amount.Minor || a.Minor > maxFen) {
		return result, fmt.Errorf("%w: invalid original amount", paykoi.ErrInvalidRequest)
	}
	biz["refund_amount"] = formatFen(req.Amount.Minor)
	if req.Reason != "" {
		if !utf8.ValidString(req.Reason) || utf8.RuneCountInString(req.Reason) > 256 ||
			strings.IndexFunc(req.Reason, unicode.IsControl) >= 0 {
			return result, fmt.Errorf("%w: invalid refund reason", paykoi.ErrInvalidRequest)
		}
		biz["refund_reason"] = req.Reason
	}
	if err := c.checkWriteRef(ctx, req.Ref.Payment, biz); err != nil {
		return result, err
	}
	var response struct {
		refundIdentity
		FundChange string      `json:"fund_change"`
		RefundFee  json.Number `json:"refund_fee"`
	}
	if err := c.call(ctx, "alipay.trade.refund", biz, &response); err != nil {
		return result, err
	}
	ref, err := response.match(req.Ref)
	if err != nil {
		return result, err
	}
	total, ok := parseNonnegativeFen(response.RefundFee.String())
	if !ok || (response.FundChange == "Y" && total < req.Amount.Minor) ||
		(req.OriginalAmount != nil && total > req.OriginalAmount.Minor) {
		return result, fmt.Errorf("%w: invalid cumulative refund amount", paykoi.ErrInvalidResponse)
	}
	when, err := parseTime(response.RefundTime)
	if err != nil {
		return result, err
	}
	result.Ref, result.RawStatus = ref, response.FundChange
	result.RefundedTotal = &paykoi.Amount{Minor: total, Currency: paykoi.CNY}
	// N may be a replay of an earlier success. It does not prove failure.
	if response.FundChange == "Y" {
		result.State, result.SucceededAt = paykoi.OperationSucceeded, when
	}
	return result, nil
}

type refundIdentity struct {
	OrderID        string `json:"out_trade_no"`
	TradeID        string `json:"trade_no"`
	RequestID      string `json:"out_request_no"`
	Currency       string `json:"trans_currency"`
	RefundCurrency string `json:"refund_currency"`
	RefundTime     string `json:"gmt_refund_pay"`
}

func (r refundIdentity) match(ref paykoi.RefundRef) (paykoi.RefundRef, error) {
	if (r.Currency != "" && r.Currency != paykoi.CNY) ||
		(r.RefundCurrency != "" && r.RefundCurrency != paykoi.CNY) {
		return ref, fmt.Errorf("%w: unexpected refund currency", paykoi.ErrInvalidResponse)
	}
	if r.RequestID != "" && r.RequestID != ref.RequestID {
		return ref, fmt.Errorf("%w: refund request ID mismatch", paykoi.ErrInvalidResponse)
	}
	payment, err := matchPayment(ref.Payment, r.OrderID, r.TradeID)
	ref.Payment = payment
	return ref, err
}

// LookupRefund looks up a single refund by original trade and RequestID.
// A successful API call without a refund status can be an early query.
// Keep the refund unresolved until a later query confirms it.
func (c *Client) LookupRefund(ctx context.Context, ref paykoi.RefundRef) (paykoi.Refund, error) {
	result := paykoi.Refund{Account: c.account(), Ref: ref, State: paykoi.OperationUnknown}
	biz, err := refundParams(ref)
	if err != nil {
		return result, err
	}
	type lookupResponse struct {
		refundIdentity
		Status string      `json:"refund_status"`
		Amount json.Number `json:"refund_amount"`
		Total  json.Number `json:"total_amount"`
	}
	var response lookupResponse
	if err := c.call(ctx, "alipay.trade.fastpay.refund.query", biz, &response); err != nil {
		return result, err
	}
	// The gateway can return just its success code, with no refund record.
	if response == (lookupResponse{}) {
		return result, nil
	}
	if response.RequestID == "" {
		return result, fmt.Errorf("%w: missing refund request ID", paykoi.ErrInvalidResponse)
	}
	matched, err := response.match(ref)
	if err != nil {
		return result, err
	}
	var amount *paykoi.Amount
	if response.Amount != "" {
		fen, ok := parseFen(response.Amount.String())
		if !ok {
			return result, fmt.Errorf("%w: invalid refund amount", paykoi.ErrInvalidResponse)
		}
		amount = &paykoi.Amount{Minor: fen, Currency: paykoi.CNY}
	}
	if response.Total != "" {
		total, ok := parseFen(response.Total.String())
		if !ok || (amount != nil && amount.Minor > total) {
			return result, fmt.Errorf("%w: invalid original amount", paykoi.ErrInvalidResponse)
		}
	}
	when, err := parseTime(response.RefundTime)
	if err != nil {
		return result, err
	}
	result.Ref, result.RawStatus, result.Amount = matched, response.Status, amount
	if response.Status == "REFUND_SUCCESS" {
		result.State, result.SucceededAt = paykoi.OperationSucceeded, when
	}
	return result, nil
}
