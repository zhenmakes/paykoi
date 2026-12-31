// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package stripe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/stripe/stripe-go/v87"
	"github.com/zhenmakes/paykoi"
)

var _ paykoi.EventVerifier = (*Client)(nil)

var eventIDPattern = regexp.MustCompile(`^evt_[A-Za-z0-9_-]{1,251}$`)

// CheckoutEvent identifies an authenticated Stripe snapshot. An empty
// SessionID means the event does not describe a supported one-time checkout.
// Retrieve the Session and match it to the merchant's order before fulfillment.
type CheckoutEvent struct {
	ID, Type, SessionID string
	Payment             paykoi.PaymentSnapshot
}

// VerifyCheckoutEvent authenticates the original, size-limited JSON POST.
// Unrelated events retain their ID and type so the host can acknowledge them.
func (c *Client) VerifyCheckoutEvent(ctx context.Context, input paykoi.WebhookInput) (CheckoutEvent, error) {
	event, _, err := c.verifyEvent(ctx, input)
	return event, err
}

// VerifyEvents returns one observation from a Stripe test-mode webhook.
// Deduplicate by event ID and acknowledge only after durable acceptance.
func (c *Client) VerifyEvents(ctx context.Context, input paykoi.WebhookInput) (paykoi.EventBatch, error) {
	_, event, err := c.verifyEvent(ctx, input)
	if err != nil {
		return paykoi.EventBatch{}, err
	}
	return paykoi.EventBatch{
		Events: []paykoi.Event{event},
		Ack:    paykoi.Acknowledgement{StatusCode: http.StatusOK},
	}, nil
}

func (c *Client) verifyEvent(ctx context.Context, in paykoi.WebhookInput) (CheckoutEvent, paykoi.Event, error) {
	if err := ctx.Err(); err != nil {
		return CheckoutEvent{}, paykoi.Event{}, err
	}
	if c == nil || !secretPattern.MatchString(c.webhookSecret) {
		return CheckoutEvent{}, paykoi.Event{}, paykoi.ErrInvalidRequest
	}
	media, params, err := mime.ParseMediaType(singleHeader(in.Header, "Content-Type"))
	if in.Method != http.MethodPost || err != nil || media != "application/json" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		return CheckoutEvent{}, paykoi.Event{}, paykoi.ErrInvalidResponse
	}
	header := singleHeader(in.Header, "Stripe-Signature")
	sent, ok := signatureTime(header)
	if !ok {
		return CheckoutEvent{}, paykoi.Event{}, paykoi.ErrInvalidSignature
	}
	// Use the SDK's signature, recency and API compatibility checks. Never
	// propagate its diagnostic messages, which can include secret fragments.
	raw := bytes.Clone(in.Body)
	e, err := sdk.ConstructEvent(raw, header, c.webhookSecret)
	if errors.Is(err, sdk.ErrWebhookNoValidSignature) || errors.Is(err, sdk.ErrWebhookInvalidHeader) ||
		errors.Is(err, sdk.ErrWebhookNotSigned) || errors.Is(err, sdk.ErrWebhookTooOld) || errors.Is(err, sdk.ErrWebhookEmptySecret) {
		return CheckoutEvent{}, paykoi.Event{}, paykoi.ErrInvalidSignature
	}
	if err != nil || !testObject(raw) || e.Account != "" || e.Context != "" ||
		!eventIDPattern.MatchString(e.ID) || !validText(string(e.Type), 255) ||
		e.Created <= 0 || e.Data == nil || e.Data.Object == nil {
		return CheckoutEvent{}, paykoi.Event{}, paykoi.ErrInvalidResponse
	}
	if live, present := e.Data.Object["livemode"]; present && live != false {
		return CheckoutEvent{}, paykoi.Event{}, paykoi.ErrInvalidResponse
	}
	out, err := checkoutEvent(e)
	if err != nil {
		return CheckoutEvent{}, paykoi.Event{}, err
	}
	occurred := time.Unix(e.Created, 0).UTC()
	event := paykoi.Event{
		Account: account(), Source: "webhook", EventID: out.ID, RawType: out.Type, Version: e.APIVersion,
		OccurredAt: &occurred, SentAt: &sent, ReceivedAt: in.ReceivedAt.UTC(),
	}
	switch {
	case out.SessionID == "":
		event.Data = paykoi.Unresolved{Reason: "unsupported_event"}
	case out.Payment.State == paykoi.PaymentUnknown:
		event.Data = paykoi.Unresolved{
			ResourceType: "checkout.session", ResourceID: out.SessionID, Payment: &out.Payment.Ref,
			RawStatus: out.Payment.RawSubStatus, Reason: "async_payment_failed",
		}
	default:
		event.Data = paykoi.PaymentChanged{Payment: out.Payment}
	}
	return out, event, nil
}

func checkoutEvent(e sdk.Event) (CheckoutEvent, error) {
	out := CheckoutEvent{ID: e.ID, Type: string(e.Type), Payment: paykoi.PaymentSnapshot{State: paykoi.PaymentUnknown}}
	switch e.Type {
	case sdk.EventTypeCheckoutSessionCompleted, sdk.EventTypeCheckoutSessionAsyncPaymentSucceeded,
		sdk.EventTypeCheckoutSessionAsyncPaymentFailed, sdk.EventTypeCheckoutSessionExpired:
	default:
		return out, nil
	}
	var s sdk.CheckoutSession
	if e.Data.Object["livemode"] != false || json.Unmarshal(e.Data.Raw, &s) != nil ||
		s.Object != "checkout.session" || !validSessionID(s.ID) {
		return CheckoutEvent{}, paykoi.ErrInvalidResponse
	}
	if s.Mode == sdk.CheckoutSessionModeSetup || s.Mode == sdk.CheckoutSessionModeSubscription {
		return out, nil
	}
	p, err := sessionSnapshot(&s)
	if err != nil {
		return CheckoutEvent{}, err
	}
	// Completion can precede settlement for delayed payment methods.
	switch e.Type {
	case sdk.EventTypeCheckoutSessionCompleted:
		if s.Status != sdk.CheckoutSessionStatusComplete || (p.State != paykoi.PaymentPaid && p.State != paykoi.PaymentPending) {
			return CheckoutEvent{}, paykoi.ErrInvalidResponse
		}
	case sdk.EventTypeCheckoutSessionAsyncPaymentSucceeded:
		if p.State != paykoi.PaymentPaid {
			return CheckoutEvent{}, paykoi.ErrInvalidResponse
		}
	case sdk.EventTypeCheckoutSessionAsyncPaymentFailed:
		if s.Status != sdk.CheckoutSessionStatusComplete || p.State != paykoi.PaymentPending {
			return CheckoutEvent{}, paykoi.ErrInvalidResponse
		}
		p.State = paykoi.PaymentUnknown
	case sdk.EventTypeCheckoutSessionExpired:
		if p.State != paykoi.PaymentClosed {
			return CheckoutEvent{}, paykoi.ErrInvalidResponse
		}
	}
	out.SessionID, out.Payment = s.ID, p
	return out, nil
}

func singleHeader(h http.Header, name string) string {
	var value string
	for key, values := range h {
		if strings.EqualFold(key, name) {
			if len(values) != 1 || value != "" || values[0] == "" {
				return ""
			}
			value = values[0]
		}
	}
	return value
}

// Stripe can send several v1 signatures during key rotation. There must be
// exactly one timestamp. The SDK only rejects old timestamps, so check both
// directions against the server clock, independent of caller-supplied metadata.
func signatureTime(header string) (time.Time, bool) {
	var sent time.Time
	for part := range strings.SplitSeq(header, ",") {
		key, value, _ := strings.Cut(part, "=")
		if strings.TrimSpace(key) != key {
			return time.Time{}, false
		}
		if key != "t" {
			continue
		}
		seconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || seconds <= 0 || strconv.FormatInt(seconds, 10) != value || !sent.IsZero() {
			return time.Time{}, false
		}
		sent = time.Unix(seconds, 0).UTC()
	}
	return sent, !sent.IsZero() && time.Since(sent).Abs() <= sdk.WebhookDefaultTolerance
}

// Sandbox objects must explicitly declare livemode=false. The SDK's bool
// cannot distinguish a missing or null value from a genuine test object.
func testObject(data []byte) bool {
	var fields map[string]json.RawMessage
	if !utf8.Valid(data) || json.Unmarshal(data, &fields) != nil || string(fields["livemode"]) != "false" {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return uniqueKeys(dec, 0)
}

// encoding/json otherwise accepts duplicate keys and matches struct fields
// case-insensitively. Walk every signed object, including nested arrays.
func uniqueKeys(d *json.Decoder, depth int) bool {
	token, err := d.Token()
	if err != nil || depth > 64 {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return true
	}
	seen := make(map[string]bool)
	for d.More() {
		if delim == '{' {
			token, err := d.Token()
			key, ok := token.(string)
			key = strings.ToLower(strings.ToUpper(key))
			if err != nil || !ok || seen[key] {
				return false
			}
			seen[key] = true
		}
		if !uniqueKeys(d, depth+1) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}
