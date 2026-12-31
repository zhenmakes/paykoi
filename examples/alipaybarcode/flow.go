// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Package alipaybarcode shows how to resolve an uncertain barcode payment
// using read-only lookups. It never needs the customer's payment code.
package alipaybarcode

import (
	"context"
	"regexp"
	"time"

	"github.com/zhenmakes/paykoi"
)

var (
	accountID = regexp.MustCompile(`^[0-9]{1,32}$`)
	orderID   = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)
	tradeID   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

func validAccount(a paykoi.AccountRef) bool {
	return a.Provider == "alipay" && (a.Environment == "sandbox" || a.Environment == "production") &&
		accountID.MatchString(a.AppID) && accountID.MatchString(a.MerchantID) && a.SubMerchantID == "" &&
		(a.AuthorizedAppID == "" || accountID.MatchString(a.AuthorizedAppID))
}

// Confirm checks the original order after a pending payment (10003) or a
// communication failure. Load account, ref and expected from trusted records.
// Only a verified PaymentPaid permits idempotent fulfillment. An error, unknown
// state or still-pending twelfth lookup needs a decision by the host.
func Confirm(ctx context.Context, lookup paykoi.PaymentLookup, account paykoi.AccountRef, ref paykoi.PaymentRef, expected paykoi.Amount) (paykoi.PaymentSnapshot, error) {
	if lookup == nil || !validAccount(account) || !orderID.MatchString(ref.OrderID) ||
		ref.PaymentID != "" || (ref.TradeID != "" && !tradeID.MatchString(ref.TradeID)) ||
		expected.Currency != paykoi.CNY || expected.Minor <= 0 || expected.Minor > 10_000_000_000 {
		return paykoi.PaymentSnapshot{}, paykoi.ErrInvalidRequest
	}
	unknown := paykoi.PaymentSnapshot{Account: account, Ref: ref, State: paykoi.PaymentUnknown}
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			return unknown, ctx.Err()
		case <-time.After(5 * time.Second):
		}
		s, err := lookup.Lookup(ctx, unknown.Ref)
		if err != nil {
			return unknown, err
		}
		if s.Account != account || s.Amount != expected || s.Ref.OrderID != ref.OrderID || s.Ref.PaymentID != "" ||
			(unknown.Ref.TradeID != "" && s.Ref.TradeID != unknown.Ref.TradeID) ||
			(s.Ref.TradeID != "" && !tradeID.MatchString(s.Ref.TradeID)) ||
			(s.State == paykoi.PaymentPaid && s.Ref.TradeID == "") {
			return unknown, paykoi.ErrInvalidResponse
		}
		if s.State != paykoi.PaymentPending || attempt == 12 {
			return s, nil
		}
		// A newly created trade may lack a trade ID. Pin it as soon as it appears.
		unknown.Ref.TradeID = s.Ref.TradeID
	}
}
