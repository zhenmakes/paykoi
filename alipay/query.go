// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/zhenmakes/paykoi"
)

var _ paykoi.PaymentLookup = (*Client)(nil)

func (c *Client) account() paykoi.AccountRef {
	return paykoi.AccountRef{
		Provider: "alipay", Environment: string(c.environment.normalized()),
		AppID: c.appID, MerchantID: c.sellerID, AuthorizedAppID: c.authAppID,
	}
}

func formatFen(fen int64) string {
	return fmt.Sprintf("%d.%02d", fen/100, fen%100)
}

// Alipay trade dates have no zone offset. A missing timestamp stays unknown.
func parseTime(s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	layout := time.DateTime
	if extra := len(s) - len(time.DateTime); extra >= 2 && extra <= 4 {
		layout += ".000"[:extra]
	}
	t, err := time.ParseInLocation(layout, s, chinaTime)
	if err != nil || t.Format(layout) != s {
		return nil, fmt.Errorf("%w: invalid trade timestamp", paykoi.ErrInvalidResponse)
	}
	utc := t.UTC()
	return &utc, nil
}

var tradeIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func paymentParams(ref paykoi.PaymentRef) (map[string]string, error) {
	if ref.PaymentID != "" {
		return nil, fmt.Errorf("%w: use OrderID or TradeID", paykoi.ErrUnsupported)
	}
	if (ref.OrderID == "" && ref.TradeID == "") ||
		(ref.OrderID != "" && !orderID.MatchString(ref.OrderID)) ||
		(ref.TradeID != "" && !tradeIDPattern.MatchString(ref.TradeID)) {
		return nil, fmt.Errorf("%w: invalid trade reference", paykoi.ErrInvalidRequest)
	}
	biz := make(map[string]string)
	if ref.OrderID != "" {
		biz["out_trade_no"] = ref.OrderID
	}
	if ref.TradeID != "" {
		biz["trade_no"] = ref.TradeID
	}
	return biz, nil
}

func matchPayment(ref paykoi.PaymentRef, order, trade string) (paykoi.PaymentRef, error) {
	if !orderID.MatchString(order) || !tradeIDPattern.MatchString(trade) ||
		(ref.OrderID != "" && ref.OrderID != order) || (ref.TradeID != "" && ref.TradeID != trade) {
		return ref, fmt.Errorf("%w: invalid or mismatched trade reference", paykoi.ErrInvalidResponse)
	}
	return paykoi.PaymentRef{OrderID: order, TradeID: trade}, nil
}

func snapshot(p paykoi.Payment, account paykoi.AccountRef) paykoi.PaymentSnapshot {
	result := paykoi.PaymentSnapshot{
		Account: account, Ref: paykoi.PaymentRef{OrderID: p.OrderID, TradeID: p.TradeID},
		Amount: p.Amount, RawStatus: p.RawStatus, State: paykoi.PaymentUnknown,
	}
	switch p.Status {
	case paykoi.StatusPending:
		result.State = paykoi.PaymentPending
	case paykoi.StatusPaid:
		result.State, result.Captured = paykoi.PaymentPaid, &p.Amount
	}
	// TRADE_CLOSED alone can mean a full refund or an unpaid closure.
	return result
}

// Lookup accepts a merchant order ID, Alipay trade ID or both. A bare
// TRADE_CLOSED and unrecognized statuses require reconciliation.
func (c *Client) Lookup(ctx context.Context, ref paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
	unknown := paykoi.PaymentSnapshot{Account: c.account(), Ref: ref, State: paykoi.PaymentUnknown}
	biz, err := paymentParams(ref)
	if err != nil {
		return unknown, err
	}
	var result struct {
		transaction
		PayDate          string `json:"send_pay_date"`
		AdditionalStatus string `json:"additional_status"`
	}
	if err := c.call(ctx, "alipay.trade.query", biz, &result); err != nil {
		return unknown, err
	}
	// Alipay can omit trade_no while the trade is still being created.
	if result.TradeID == "" && ref.TradeID == "" && result.OrderID == ref.OrderID &&
		result.Status == "WAIT_BUYER_PAY" && result.PayDate == "" && result.AdditionalStatus == "" {
		amount, err := result.transaction.amount()
		if err != nil {
			return unknown, err
		}
		unknown.State, unknown.RawStatus, unknown.Amount = paykoi.PaymentPending, result.Status, amount
		return unknown, nil
	}
	if _, err = matchPayment(ref, result.OrderID, result.TradeID); err != nil {
		return unknown, err
	}
	p, err := result.payment()
	if err != nil {
		return unknown, err
	}
	s := snapshot(p, c.account())
	if s.SellerReceivedAt, err = parseTime(result.PayDate); err != nil {
		return unknown, err
	}
	if s.State == paykoi.PaymentPending && s.SellerReceivedAt != nil {
		return unknown, fmt.Errorf("%w: pending trade has payment time", paykoi.ErrInvalidResponse)
	}
	// SELLER_NOT_RECEIVED qualifies even a successful buyer payment.
	// New qualifiers also require review before any fulfillment.
	if result.AdditionalStatus != "" {
		s.RawSubStatus = result.AdditionalStatus
		s.State, s.Captured = paykoi.PaymentUnknown, nil
	}
	return s, nil
}

// Query preserves the original compact view. StatusClosed does not distinguish
// a refunded payment from an unpaid closure. Use Lookup for reconciliation.
func (c *Client) Query(ctx context.Context, id string) (paykoi.Payment, error) {
	unknown := paykoi.Payment{OrderID: id, Status: paykoi.StatusUnknown}
	s, err := c.Lookup(ctx, paykoi.PaymentRef{OrderID: id})
	if err != nil {
		return unknown, err
	}
	status := paykoi.Status(s.State)
	if s.RawStatus == "TRADE_CLOSED" {
		status = paykoi.StatusClosed
	}
	if s.Ref.TradeID == "" || status == paykoi.StatusUnknown {
		return unknown, fmt.Errorf("%w: incomplete or unknown trade", paykoi.ErrInvalidResponse)
	}
	return paykoi.Payment{OrderID: id, TradeID: s.Ref.TradeID, Amount: s.Amount, Status: status, RawStatus: s.RawStatus}, nil
}
