// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import (
	"context"
	"net/http"
	"time"
)

// WebhookInput carries the original body and headers before middleware parsing.
// Callers must bound the body while reading the HTTP request.
type WebhookInput struct {
	Method, RequestURI string
	Header             http.Header
	Body               []byte
	ReceivedAt         time.Time
}

type EventVerifier interface {
	VerifyEvents(context.Context, WebhookInput) (EventBatch, error)
}

// EventBatch is returned only after successful authentication. The application
// decides when processing or durable acceptance permits the success response.
type EventBatch struct {
	Events []Event
	Ack    Acknowledgement
}

type Acknowledgement struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

// Event describes a verified observation, not an instruction to fulfill.
// Redeliveries and active queries may describe the same financial operation.
type Event struct {
	Account                     AccountRef
	Source, EventID, DeliveryID string
	RawType, Version            string
	OccurredAt, SentAt          *time.Time
	ReceivedAt                  time.Time
	Data                        EventData
}

type EventKind string

const (
	EventPaymentChanged      EventKind = "payment.changed"
	EventRefundChanged       EventKind = "refund.changed"
	EventSubscriptionChanged EventKind = "subscription.changed"
	EventUnresolved          EventKind = "unresolved"
)

type EventData interface{ Kind() EventKind }

type PaymentChanged struct{ Payment PaymentSnapshot }
type RefundChanged struct{ Refund Refund }

// SubscriptionChanged is a contract update, not evidence of a collection.
// Nil fields indicate details not supplied by this event.
type SubscriptionChanged struct {
	SubscriptionID    string
	Change            string
	State             string
	PeriodEnd         *time.Time
	CancelAtPeriodEnd *bool
	RelatedPayment    *PaymentRef
}

// Unresolved identifies an authenticated event needing reconciliation.
type Unresolved struct {
	ResourceType, ResourceID string
	Payment                  *PaymentRef
	RawStatus, Reason        string
}

func (PaymentChanged) Kind() EventKind      { return EventPaymentChanged }
func (RefundChanged) Kind() EventKind       { return EventRefundChanged }
func (SubscriptionChanged) Kind() EventKind { return EventSubscriptionChanged }
func (Unresolved) Kind() EventKind          { return EventUnresolved }
