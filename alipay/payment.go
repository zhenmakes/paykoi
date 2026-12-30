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

// VerifyNotify authenticates a decoded POST form and checks the configured
// merchant and application. The caller must match the order and amount and
// handle repeat notifications idempotently.
func (c *Client) VerifyNotify(form url.Values) (paykoi.Payment, error) {
	for name, values := range form {
		if len(values) != 1 || name == "" || strings.ContainsAny(name, "&=") {
			return paykoi.Payment{}, paykoi.ErrInvalidResponse
		}
	}
	if form.Get("sign_type") != "RSA2" {
		return paykoi.Payment{}, paykoi.ErrInvalidSignature
	}
	if err := c.verify(canonical(form, true), form.Get("sign")); err != nil {
		return paykoi.Payment{}, err
	}
	if form.Get("app_id") != c.appID || form.Get("seller_id") != c.sellerID {
		return paykoi.Payment{}, fmt.Errorf("%w: application or seller mismatch", paykoi.ErrInvalidResponse)
	}
	tx := transaction{
		OrderID: form.Get("out_trade_no"), TradeID: form.Get("trade_no"),
		Total: json.Number(form.Get("total_amount")), Currency: form.Get("trans_currency"),
		Status: form.Get("trade_status"),
	}
	return tx.payment()
}

type transaction struct {
	OrderID  string      `json:"out_trade_no"`
	TradeID  string      `json:"trade_no"`
	Status   string      `json:"trade_status"`
	Total    json.Number `json:"total_amount"`
	Currency string      `json:"trans_currency"`
}

func (tx transaction) payment() (paykoi.Payment, error) {
	if !orderID.MatchString(tx.OrderID) || strings.TrimSpace(tx.TradeID) == "" || len(tx.TradeID) > 64 {
		return paykoi.Payment{}, fmt.Errorf("%w: invalid order or trade ID", paykoi.ErrInvalidResponse)
	}
	fen, ok := parseFen(tx.Total.String())
	if !ok || (tx.Currency != "" && tx.Currency != paykoi.CNY) {
		return paykoi.Payment{}, fmt.Errorf("%w: invalid amount or currency", paykoi.ErrInvalidResponse)
	}
	var status paykoi.Status
	switch tx.Status {
	case "WAIT_BUYER_PAY":
		status = paykoi.StatusPending
	case "TRADE_SUCCESS", "TRADE_FINISHED":
		status = paykoi.StatusPaid
	case "TRADE_CLOSED":
		status = paykoi.StatusClosed
	default:
		return paykoi.Payment{}, fmt.Errorf("%w: unrecognized trade status", paykoi.ErrInvalidResponse)
	}
	return paykoi.Payment{
		OrderID: tx.OrderID, TradeID: tx.TradeID, Status: status, RawStatus: tx.Status,
		Amount: paykoi.Amount{Minor: fen, Currency: paykoi.CNY},
	}, nil
}

var yuanAmount = regexp.MustCompile(`^[0-9]{1,9}(\.[0-9]{1,2})?$`)

func parseFen(yuan string) (int64, bool) {
	if !yuanAmount.MatchString(yuan) {
		return 0, false
	}
	whole, fraction, _ := strings.Cut(yuan, ".")
	fen, err := strconv.ParseInt(whole+(fraction + "00")[:2], 10, 64)
	return fen, err == nil && fen >= 1 && fen <= maxFen
}
