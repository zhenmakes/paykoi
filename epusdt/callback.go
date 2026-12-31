// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package epusdt

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"github.com/zhenmakes/paykoi"
)

// Callback describes a signed GMPay success. Match the order, trade, CNY
// amount, actual USDT and recipient against the saved Transaction. Deduplicate
// BlockTransactionID and send Ack only after durable acceptance.
type Callback struct {
	PID, TradeID, OrderID string
	Amount                paykoi.Amount
	ActualAmount          string
	ReceiveAddress        string
	BlockTransactionID    string // Lowercase TRON transaction hash.
	Ack                   paykoi.Acknowledgement
}

var hashPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

// VerifyCallback checks the original JSON POST against this client's PID and
// secret. The default GMPay callback omits network and fiat currency.
func (c *Client) VerifyCallback(ctx context.Context, in paykoi.WebhookInput) (Callback, error) {
	if err := ctx.Err(); err != nil {
		return Callback{}, err
	}
	if c == nil || c.http == nil {
		return Callback{}, paykoi.ErrInvalidRequest
	}
	media, params, err := mime.ParseMediaType(in.Header.Get("Content-Type"))
	if err != nil || in.Method != http.MethodPost || len(in.Header.Values("Content-Type")) != 1 ||
		media != "application/json" || len(in.Body) > maxBody ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		return Callback{}, paykoi.ErrInvalidResponse
	}
	data, err := decodeFields(in.Body)
	if err != nil {
		return Callback{}, err
	}
	fiat, actual, err := amounts(data)
	if err != nil {
		return Callback{}, err
	}
	sig, _ := data["signature"].(string)
	if data["pid"] != c.pid || !hmac.Equal([]byte(sig), []byte(c.signature(data))) {
		return Callback{}, paykoi.ErrInvalidSignature
	}
	orderID, _ := data["order_id"].(string)
	tradeID, _ := data["trade_id"].(string)
	address, _ := data["receive_address"].(string)
	hash, _ := data["block_transaction_id"].(string)
	// Version 2 additionally signs the network of the settled transaction.
	if !validOrderID(orderID) || !tradePattern.MatchString(tradeID) ||
		!addressPattern.MatchString(address) || !hashPattern.MatchString(hash) ||
		data["token"] != "USDT" || data["status"] != json.Number("2") ||
		(data["network"] == nil && len(data) != 10) ||
		(data["network"] != nil && (len(data) != 11 || data["network"] != "tron")) {
		return Callback{}, paykoi.ErrInvalidResponse
	}
	return Callback{
		PID: c.pid, OrderID: orderID, TradeID: tradeID, Amount: fiat, ActualAmount: actual,
		ReceiveAddress: address, BlockTransactionID: strings.ToLower(hash),
		Ack: paykoi.Acknowledgement{StatusCode: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte("ok")},
	}, nil
}
