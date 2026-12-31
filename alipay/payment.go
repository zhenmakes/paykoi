// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/zhenmakes/paykoi"
)

// VerifyNotify authenticates a decoded POST form. It rejects refunds, splits
// and unknown events. For compatibility a bare TRADE_CLOSED still returns
// StatusClosed, which does not prove that no money changed hands. Use
// VerifyEvents for new integrations. Match the order and amount and handle
// repeat notifications idempotently.
func (c *Client) VerifyNotify(form url.Values) (paykoi.Payment, error) {
	event, err := c.verifyTradeForm(form, true)
	if err != nil {
		return paykoi.Payment{}, err
	}
	change, ok := event.Data.(paykoi.PaymentChanged)
	if !ok {
		return paykoi.Payment{}, fmt.Errorf("%w: not a payment notification", paykoi.ErrInvalidResponse)
	}
	p := change.Payment
	return paykoi.Payment{
		OrderID: p.Ref.OrderID, TradeID: p.Ref.TradeID, Amount: p.Amount,
		Status: paykoi.Status(p.State), RawStatus: p.RawStatus,
	}, nil
}

type transaction struct {
	OrderID  string      `json:"out_trade_no"`
	TradeID  string      `json:"trade_no"`
	Status   string      `json:"trade_status"`
	Total    json.Number `json:"total_amount"`
	Currency string      `json:"trans_currency"`
}

func (tx transaction) amount() (paykoi.Amount, error) {
	fen, ok := parseFen(tx.Total.String())
	if !ok || (tx.Currency != "" && tx.Currency != paykoi.CNY) {
		return paykoi.Amount{}, fmt.Errorf("%w: invalid amount or currency", paykoi.ErrInvalidResponse)
	}
	return paykoi.Amount{Minor: fen, Currency: paykoi.CNY}, nil
}

func (tx transaction) payment() (paykoi.Payment, error) {
	if !orderID.MatchString(tx.OrderID) || !tradeIDPattern.MatchString(tx.TradeID) || strings.TrimSpace(tx.Status) == "" {
		return paykoi.Payment{}, fmt.Errorf("%w: invalid trade identity or status", paykoi.ErrInvalidResponse)
	}
	amount, err := tx.amount()
	if err != nil {
		return paykoi.Payment{}, err
	}
	status := paykoi.StatusUnknown
	switch tx.Status {
	case "WAIT_BUYER_PAY":
		status = paykoi.StatusPending
	case "TRADE_SUCCESS", "TRADE_FINISHED":
		status = paykoi.StatusPaid
	case "TRADE_CLOSED":
		status = paykoi.StatusClosed
	}
	return paykoi.Payment{
		OrderID: tx.OrderID, TradeID: tx.TradeID, Status: status, RawStatus: tx.Status,
		Amount: amount,
	}, nil
}

var yuanAmount = regexp.MustCompile(`^[0-9]{1,9}(\.[0-9]{1,2})?$`)

func parseFen(yuan string) (int64, bool) {
	fen, ok := parseNonnegativeFen(yuan)
	return fen, ok && fen > 0
}

func parseNonnegativeFen(yuan string) (int64, bool) {
	if !yuanAmount.MatchString(yuan) {
		return 0, false
	}
	whole, fraction, _ := strings.Cut(yuan, ".")
	fen, err := strconv.ParseInt(whole+(fraction + "00")[:2], 10, 64)
	return fen, err == nil && fen <= maxFen
}
