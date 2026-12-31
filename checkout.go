// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import (
	"context"
	"time"
)

type StartRequest struct {
	Order          CreateRequest
	IdempotencyKey string
}

// CheckoutSession tells the buyer how to continue. This is not proof of payment.
type CheckoutSession struct {
	Account   AccountRef
	Ref       PaymentRef
	SessionID string
	ExpiresAt *time.Time
	Next      Action
}

type Action interface{ ActionKind() string }

type Redirect struct{ URL string }

func (Redirect) ActionKind() string { return "redirect" }

// QRCode carries the exact provider payload to encode as a QR image.
type QRCode struct{ Content string }

func (QRCode) ActionKind() string { return "qr_code" }

type Starter interface {
	Start(context.Context, StartRequest) (CheckoutSession, error)
}
