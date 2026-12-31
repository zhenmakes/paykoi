// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import (
	"context"
	"errors"
	"time"
)

// ErrUnsupported identifies an option or operation unavailable on this product.
var ErrUnsupported = errors.New("paykoi: unsupported operation or option")

// AccountRef names a trusted account without exposing any credentials.
type AccountRef struct {
	Provider, Environment            string
	MerchantID, AppID, SubMerchantID string
	// AuthorizedAppID identifies the merchant app when AppID belongs to an ISV.
	AuthorizedAppID string
}

// PaymentRef separates the merchant's payment order from the provider's
// payment object and transaction. An unavailable identifier stays empty.
type PaymentRef struct {
	OrderID, PaymentID, TradeID string
}

// PaymentState describes the original collection independently of refunds.
type PaymentState string

const (
	PaymentUnknown PaymentState = "unknown"
	PaymentPending PaymentState = "pending"
	PaymentPaid    PaymentState = "paid"
	PaymentClosed  PaymentState = "closed"
)

// PaymentSnapshot reports cumulative amounts, never accounting deltas.
// Nil amounts and times were not established by this observation.
type PaymentSnapshot struct {
	Account                        AccountRef
	Ref                            PaymentRef
	State                          PaymentState
	RawStatus, RawSubStatus        string
	Amount                         Amount
	Authorized, Captured, Refunded *Amount
	PaidAt, UpdatedAt              *time.Time
	// SellerReceivedAt is distinct from PaidAt, the buyer payment time.
	SellerReceivedAt *time.Time
}

type PaymentLookup interface {
	Lookup(context.Context, PaymentRef) (PaymentSnapshot, error)
}

// OperationState describes a single operation. Unknown outcomes must be
// reconciled before a new operation is attempted.
type OperationState string

const (
	OperationUnknown   OperationState = "unknown"
	OperationPending   OperationState = "pending"
	OperationSucceeded OperationState = "succeeded"
	OperationFailed    OperationState = "failed"
	OperationClosed    OperationState = "closed"
	OperationReview    OperationState = "review"
	OperationReversed  OperationState = "reversed"
)

type CloseRequest struct {
	Ref            PaymentRef
	IdempotencyKey string
}

type OperationResult struct {
	Account     AccountRef
	Ref         PaymentRef
	OperationID string
	State       OperationState
	RawStatus   string
	UpdatedAt   *time.Time
}

// Closer closes an unpaid transaction.
type Closer interface {
	Close(context.Context, CloseRequest) (OperationResult, error)
}

// RefundRef.RequestID is the merchant's stable identifier for this refund.
// Use the same ID and parameters on retry, and a new ID for a different refund.
type RefundRef struct {
	Payment                        PaymentRef
	CaptureID, RequestID, RefundID string
}

type RefundRequest struct {
	Ref                               RefundRef
	Amount                            Amount
	OriginalAmount                    *Amount
	Reason, NotifyURL, IdempotencyKey string
}

// Refund.Amount applies to this request only. RefundedTotal, if provided,
// covers all successful refunds of the original payment. Never add the latter
// to an existing balance as an incremental refund.
type Refund struct {
	Account                AccountRef
	Ref                    RefundRef
	State                  OperationState
	RawStatus              string
	Amount, RefundedTotal  *Amount
	SucceededAt, UpdatedAt *time.Time
}

type Refunder interface {
	Refund(context.Context, RefundRequest) (Refund, error)
}

type RefundLookup interface {
	LookupRefund(context.Context, RefundRef) (Refund, error)
}
