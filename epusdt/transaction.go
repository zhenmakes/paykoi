// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package epusdt

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

// Transaction binds the merchant order to an EPUSDT checkout. Save all fields
// before redirecting the buyer. The gateway chooses the expiry and USDT amount.
type Transaction struct {
	TradeID, OrderID string
	Amount           paykoi.Amount
	ActualAmount     string // Exact decimal USDT, without trailing fractional zeros.
	ReceiveAddress   string
	PaymentURL       string
	ExpiresAt        time.Time
}

var (
	tradePattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	addressPattern = regexp.MustCompile(`^T[A-Za-z0-9]{1,127}$`)
)

func validOrderID(id string) bool {
	return id != "" && len(id) <= 128 && utf8.ValidString(id) && utf8.RuneCountInString(id) <= 32 &&
		strings.TrimSpace(id) == id && !strings.Contains(id, "&") && strings.IndexFunc(id, unicode.IsControl) < 0
}

// Inputs come from a UseNumber decoder. Trim only insignificant fractional
// zeros, never round a value to make it compare equal or pass a signature.
func decimal(raw any, scale int) string {
	n, ok := raw.(json.Number)
	if !ok || len(n) > 32 || strings.ContainsAny(n.String(), "-eE") {
		return ""
	}
	whole, frac, _ := strings.Cut(n.String(), ".")
	frac = strings.TrimRight(frac, "0")
	if len(frac) > scale || (whole == "0" && frac == "") {
		return ""
	}
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

func amounts(data map[string]any) (paykoi.Amount, string, error) {
	cny, actual := decimal(data["amount"], 2), decimal(data["actual_amount"], 6)
	whole, frac, _ := strings.Cut(cny, ".")
	minor, err := strconv.ParseInt(whole+(frac + "00")[:2], 10, 64)
	if err != nil || minor <= 1 || actual == "" {
		return paykoi.Amount{}, "", paykoi.ErrInvalidResponse
	}
	// The gateway signs numbers in plain decimal form.
	data["amount"], data["actual_amount"] = cny, actual
	return paykoi.Amount{Currency: paykoi.CNY, Minor: minor}, actual, nil
}

// CreateTransaction signs and submits a direct TRON/USDT order. Amount is in
// CNY fen and must exceed one fen. Leave ExpiresAt zero.
func (c *Client) CreateTransaction(ctx context.Context, req paykoi.CreateRequest) (Transaction, error) {
	if c == nil || c.http == nil || !validOrderID(req.OrderID) || req.Amount.Currency != paykoi.CNY ||
		req.Amount.Minor <= 1 || !req.ExpiresAt.IsZero() || !validURL(req.NotifyURL) ||
		(req.ReturnURL != "" && !validURL(req.ReturnURL)) || !utf8.ValidString(req.Subject) ||
		strings.IndexFunc(req.Subject, unicode.IsControl) >= 0 {
		return Transaction{}, paykoi.ErrInvalidRequest
	}
	fen := req.Amount.Minor
	amount := strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%02d", fen/100, fen%100), "0"), ".")
	params := map[string]any{
		"pid": c.pid, "order_id": req.OrderID, "amount": json.Number(amount),
		"currency": "cny", "network": "tron", "token": "usdt", "notify_url": req.NotifyURL,
	}
	if req.Subject != "" {
		params["name"] = req.Subject
	}
	if req.ReturnURL != "" {
		params["redirect_url"] = req.ReturnURL
	}
	data, err := c.request(ctx, "/payments/gmpay/v1/order/create-transaction", params)
	if err != nil {
		return Transaction{}, err
	}
	tradeID, _ := data["trade_id"].(string)
	address, _ := data["receive_address"].(string)
	expiry, _ := data["expiration_time"].(json.Number)
	seconds, err := expiry.Int64()
	url := c.baseURL + "/pay/checkout-counter/" + tradeID
	if err != nil || seconds <= 0 || seconds > 253402300799 || data["order_id"] != req.OrderID ||
		!tradePattern.MatchString(tradeID) || data["payment_url"] != url || data["status"] != json.Number("1") ||
		data["currency"] != paykoi.CNY || data["token"] != "USDT" || !addressPattern.MatchString(address) ||
		(data["network"] != nil && data["network"] != "tron") {
		return Transaction{}, paykoi.ErrInvalidResponse
	}
	fiat, actual, err := amounts(data)
	if err != nil || fiat != req.Amount {
		return Transaction{}, paykoi.ErrInvalidResponse
	}
	return Transaction{
		TradeID: tradeID, OrderID: req.OrderID, Amount: fiat, ActualAmount: actual,
		ReceiveAddress: address, PaymentURL: url, ExpiresAt: time.Unix(seconds, 0).UTC(),
	}, nil
}

// CheckStatus returns an unsigned display hint (1–6). Even status 2 cannot be
// used for fulfillment. Only a verified callback includes the settlement data.
func (c *Client) CheckStatus(ctx context.Context, tradeID string) (int, error) {
	if c == nil || c.http == nil || !tradePattern.MatchString(tradeID) {
		return 0, paykoi.ErrInvalidRequest
	}
	data, err := c.request(ctx, "/pay/check-status/"+tradeID, nil)
	if err != nil {
		return 0, err
	}
	raw, _ := data["status"].(json.Number)
	status, err := raw.Int64()
	if err != nil || status < 1 || status > 6 || data["trade_id"] != tradeID {
		return 0, paykoi.ErrInvalidResponse
	}
	return int(status), nil
}
