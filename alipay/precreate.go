// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/zhenmakes/paykoi"
)

// StartQR requests a face-to-face payment QR code (alipay.trade.precreate).
// Display the QR content as returned. Confirm payment separately via Lookup
// or a verified trade notification. Do not set Order.ReturnURL.
func (c *Client) StartQR(ctx context.Context, req paykoi.StartRequest) (paykoi.CheckoutSession, error) {
	if req.Order.ReturnURL != "" || req.IdempotencyKey != "" {
		return paykoi.CheckoutSession{}, fmt.Errorf("%w: QR checkout has no return URL or separate idempotency key", paykoi.ErrUnsupported)
	}
	started := time.Now()
	biz, err := checkoutParams(req.Order, started)
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	biz["product_code"] = "FACE_TO_FACE_PAYMENT"
	var result struct {
		OrderID string `json:"out_trade_no"`
		Code    string `json:"qr_code"`
	}
	err = c.callWithNotify(ctx, "alipay.trade.precreate", biz, req.Order.NotifyURL, &result)
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	if result.OrderID != req.Order.OrderID || strings.TrimSpace(result.Code) == "" ||
		len(result.Code) > 4096 || strings.IndexFunc(result.Code, unicode.IsControl) >= 0 {
		return paykoi.CheckoutSession{}, fmt.Errorf("%w: invalid QR checkout", paykoi.ErrInvalidResponse)
	}
	// The QR itself expires within two hours, even for longer-lived orders.
	// Use the start of the request as a conservative local upper bound.
	session := c.session(req.Order, paykoi.QRCode{Content: result.Code})
	limit := started.UTC().Truncate(time.Second).Add(2 * time.Hour)
	if session.ExpiresAt == nil || session.ExpiresAt.After(limit) {
		session.ExpiresAt = &limit
	}
	return session, nil
}
