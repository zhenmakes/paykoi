// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import "context"

// BarcodeRequest is a single attempt to charge a customer-presented
// payment code. Do not log or persist AuthCode, even for retries.
type BarcodeRequest struct {
	Order                           CreateRequest
	AuthCode                        string `json:"-"`
	StoreID, TerminalID, OperatorID string
	IdempotencyKey                  string
}

func (BarcodeRequest) String() string     { return "paykoi.BarcodeRequest{redacted}" }
func (b BarcodeRequest) GoString() string { return b.String() }

// BarcodePayer submits one server-side payment. A pending or unknown result
// must be resolved against the original order without resubmitting the code.
type BarcodePayer interface {
	PayBarcode(context.Context, BarcodeRequest) (PaymentSnapshot, error)
}

// CancelRequest identifies a payment whose outcome is still uncertain.
type CancelRequest struct {
	Ref            PaymentRef
	IdempotencyKey string
}

// CancelAction records the action the provider actually performed.
type CancelAction string

const (
	CancelClosed   CancelAction = "close"
	CancelRefunded CancelAction = "refund"
)

// CancelResult describes the cancellation operation, not the original sale.
// RetryRequested is a hint for the caller, never an automatic retry.
type CancelResult struct {
	OperationResult
	Action         CancelAction
	RetryRequested bool
}

// Canceler explicitly reverses an uncertain payment. A paid transaction can
// be refunded by this operation. Use Closer for an unpaid-only close.
type Canceler interface {
	Cancel(context.Context, CancelRequest) (CancelResult, error)
}
