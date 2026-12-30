// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import (
	"context"
	"errors"
	"net/url"
	"time"
)

var (
	ErrInvalidRequest   = errors.New("paykoi: invalid request or configuration")
	ErrInvalidSignature = errors.New("paykoi: missing or invalid signature")
	ErrInvalidResponse  = errors.New("paykoi: invalid response or notification")
)

// CNY is the ISO 4217 code for the Chinese yuan.
const CNY = "CNY"

// Amount uses integer minor units, e.g. fen for CNY.
type Amount struct {
	Minor    int64
	Currency string
}

// CreateRequest describes one merchant order. A zero ExpiresAt omits the deadline.
type CreateRequest struct {
	OrderID   string
	Subject   string
	Amount    Amount
	NotifyURL string
	ReturnURL string
	ExpiresAt time.Time
}

// Checkout directs the buyer to a payment page. A redirect does not confirm payment.
type Checkout struct {
	RedirectURL string
}

// Status is the normalized state of a provider transaction.
type Status string

const (
	StatusUnknown Status = "unknown"
	StatusPending Status = "pending"
	StatusPaid    Status = "paid"
	StatusClosed  Status = "closed"
)

// Payment records a provider's view of the transaction. Before fulfilling an
// order, match OrderID and Amount against the merchant's records, require
// StatusPaid and ensure each order is fulfilled at most once.
type Payment struct {
	OrderID   string // Merchant order number.
	TradeID   string // Provider transaction number.
	Amount    Amount
	Status    Status
	RawStatus string
}

// Creator prepares a checkout.
type Creator interface {
	Create(context.Context, CreateRequest) (Checkout, error)
}

// Querier looks up a payment by merchant order number.
type Querier interface {
	Query(ctx context.Context, orderID string) (Payment, error)
}

// NotifyVerifier authenticates notifications sent as form fields.
// Pass r.PostForm after a successful r.ParseForm(), without merging URL parameters.
type NotifyVerifier interface {
	VerifyNotify(url.Values) (Payment, error)
}
