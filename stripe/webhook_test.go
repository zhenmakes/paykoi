// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package stripe

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/stripe/stripe-go/v87"
	"github.com/zhenmakes/paykoi"
)

func webhookClient() *Client {
	return &Client{webhookSecret: "whsec_" + rand.Text()}
}

func eventJSON(kind, status, payment string) string {
	return fmt.Sprintf(`{
		"id":"evt_checkout1","object":"event","type":"checkout.session.%s",
		"api_version":%q,"livemode":false,"created":1735689600,
		"data":{"object":{"object":"checkout.session","id":"cs_test_123",
			"mode":"payment","livemode":false,"client_reference_id":"order1",
			"payment_intent":"pi_123","amount_total":299,"currency":"usd",
			"status":%q,"payment_status":%q}}}`, kind, sdk.APIVersion, status, payment)
}

func signedInput(c *Client, body string, at time.Time) paykoi.WebhookInput {
	signed := sdk.GenerateTestSignedPayload(&sdk.UnsignedPayload{
		Payload: []byte(body), Secret: c.webhookSecret, Timestamp: at,
	})
	return paykoi.WebhookInput{
		Method: http.MethodPost, Body: signed.Payload, ReceivedAt: at,
		Header: http.Header{
			"Content-Type":     {"application/json; charset=UTF-8"},
			"Stripe-Signature": {signed.Header},
		},
	}
}

func TestVerifyCheckoutEvents(t *testing.T) {
	c := webhookClient()
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		kind, status, payment string
		state                 paykoi.PaymentState
	}{
		{"completed", "complete", "paid", paykoi.PaymentPaid},
		{"completed", "complete", "unpaid", paykoi.PaymentPending},
		{"async_payment_succeeded", "complete", "paid", paykoi.PaymentPaid},
		{"async_payment_failed", "complete", "unpaid", paykoi.PaymentUnknown},
		{"expired", "expired", "unpaid", paykoi.PaymentClosed},
	} {
		t.Run(tc.kind+"/"+tc.payment, func(t *testing.T) {
			input := signedInput(c, eventJSON(tc.kind, tc.status, tc.payment), now)
			// Stripe can supply multiple v1 signatures during secret rotation.
			header := strings.Replace(input.Header.Get("Stripe-Signature"), ",v1=", ",v0=00,v1="+strings.Repeat("0", 64)+",v1=", 1)
			input.Header.Set("Stripe-Signature", header)
			out, err := c.VerifyCheckoutEvent(t.Context(), input)
			if err != nil || out.ID != "evt_checkout1" || out.Type != "checkout.session."+tc.kind || out.SessionID != "cs_test_123" {
				t.Fatalf("checkout event: %v", err)
			}
			p := out.Payment
			if p.Account != (paykoi.AccountRef{Provider: "stripe", Environment: "test"}) || p.State != tc.state || p.Amount != (paykoi.Amount{Minor: 299, Currency: "USD"}) ||
				p.Ref != (paykoi.PaymentRef{OrderID: "order1", PaymentID: "pi_123"}) {
				t.Fatal("unexpected checkout payment")
			}
			batch, err := c.VerifyEvents(t.Context(), input)
			if err != nil || batch.Ack.StatusCode != http.StatusOK || len(batch.Events) != 1 {
				t.Fatalf("batch: %v", err)
			}
			event := batch.Events[0]
			if event.EventID != out.ID || event.RawType != out.Type || event.Account != p.Account || event.Version != sdk.APIVersion ||
				event.SentAt == nil || !event.SentAt.Equal(now) || event.OccurredAt == nil || event.OccurredAt.Unix() != 1735689600 ||
				!event.ReceivedAt.Equal(input.ReceivedAt) {
				t.Fatal("wrong event identity or timestamps")
			}
			if tc.state == paykoi.PaymentUnknown {
				if u, ok := event.Data.(paykoi.Unresolved); !ok || u.ResourceID != out.SessionID || u.Payment == nil || *u.Payment != p.Ref {
					t.Fatal("failed delayed payment needs reconciliation")
				}
			} else if change, ok := event.Data.(paykoi.PaymentChanged); !ok || change.Payment.State != tc.state || change.Payment.Ref != p.Ref {
				t.Fatal("expected payment observation")
			}
		})
	}
}

func TestUnrelatedWebhook(t *testing.T) {
	c := webhookClient()
	for _, body := range []string{
		fmt.Sprintf(`{"object":"event","id":"evt_other","type":"customer.created","api_version":%q,
			"created":1735689600,"livemode":false,"data":{"object":{"object":"customer","id":"cus_123"}}}`, sdk.APIVersion),
		strings.Replace(eventJSON("completed", "complete", "paid"), `"mode":"payment"`, `"mode":"subscription"`, 1),
	} {
		in := signedInput(c, body, time.Now())
		out, err := c.VerifyCheckoutEvent(t.Context(), in)
		if err != nil || out.Type == "" || out.ID == "" || out.SessionID != "" || out.Payment.State != paykoi.PaymentUnknown {
			t.Fatal("unrelated event should be identifiable without a payment")
		}
		b, err := c.VerifyEvents(t.Context(), in)
		if err != nil || b.Ack.StatusCode != http.StatusOK || len(b.Events) != 1 || b.Events[0].Data.Kind() != paykoi.EventUnresolved {
			t.Fatal("expected an authenticated unresolved event")
		}
	}
}

func TestExpiredWithoutPaymentIntent(t *testing.T) {
	c := webhookClient()
	body := strings.Replace(eventJSON("expired", "expired", "unpaid"), `"pi_123"`, "null", 1)
	input := signedInput(c, body, time.Now())
	out, err := c.VerifyCheckoutEvent(t.Context(), input)
	if err != nil || out.Payment.State != paykoi.PaymentClosed || out.Payment.Ref.PaymentID != "" ||
		out.SessionID != "cs_test_123" || out.Payment.Ref.OrderID != "order1" {
		t.Fatal("an expired session may never have created a payment intent")
	}
}

func rejectWebhook(t *testing.T, c *Client, in paykoi.WebhookInput, want error) {
	t.Helper()
	event, err := c.VerifyCheckoutEvent(t.Context(), in)
	if !errors.Is(err, want) || event != (CheckoutEvent{}) || strings.Contains(err.Error(), "whsec_") {
		t.Fatal("expected redacted error without an event")
	}
	batch, err := c.VerifyEvents(t.Context(), in)
	if !errors.Is(err, want) || batch.Ack.StatusCode != 0 || len(batch.Events) != 0 {
		t.Fatal("invalid webhook returned an acknowledgement or event")
	}
}

func TestWebhookAuthentication(t *testing.T) {
	c := webhookClient()
	body := eventJSON("completed", "complete", "paid")
	now := time.Now()
	for _, offset := range []time.Duration{-6 * time.Minute, 6 * time.Minute} {
		// ReceivedAt is metadata and must not override the server's clock.
		rejectWebhook(t, c, signedInput(c, body, now.Add(offset)), paykoi.ErrInvalidSignature)
	}
	valid := signedInput(c, body, now)
	rejectWebhook(t, &Client{}, valid, paykoi.ErrInvalidRequest)
	rejectWebhook(t, webhookClient(), valid, paykoi.ErrInvalidSignature)
	for _, change := range []func(*paykoi.WebhookInput){
		func(in *paykoi.WebhookInput) { in.Body = append(in.Body, '\n') },
		func(in *paykoi.WebhookInput) { in.Header.Del("Stripe-Signature") },
		func(in *paykoi.WebhookInput) { in.Header.Add("Stripe-Signature", "x") },
		func(in *paykoi.WebhookInput) { in.Header["stripe-signature"] = []string{"x"} },
		func(in *paykoi.WebhookInput) {
			in.Header.Set("Stripe-Signature", "t=1,"+in.Header.Get("Stripe-Signature"))
		},
		func(in *paykoi.WebhookInput) {
			in.Header.Set("Stripe-Signature", strings.ReplaceAll(in.Header.Get("Stripe-Signature"), "v1=", "v0="))
		},
	} {
		input := signedInput(c, body, now)
		change(&input)
		rejectWebhook(t, c, input, paykoi.ErrInvalidSignature)
	}
	input := signedInput(c, body, now)
	input.Method = http.MethodGet
	rejectWebhook(t, c, input, paykoi.ErrInvalidResponse)
	input.Method = http.MethodPost
	input.Header.Add("Content-Type", "application/json")
	rejectWebhook(t, c, input, paykoi.ErrInvalidResponse)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.VerifyCheckoutEvent(ctx, valid); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestSignedInvalidWebhook(t *testing.T) {
	c := webhookClient()
	body := eventJSON("completed", "complete", "paid")
	for name, invalid := range map[string]string{
		"live event":      strings.Replace(body, `"livemode":false`, `"livemode":true`, 1),
		"missing mode":    strings.Replace(body, `"livemode":false,`, "", 1),
		"live session":    strings.Replace(body, `"livemode":false,"client`, `"livemode":true,"client`, 1),
		"missing sandbox": strings.Replace(body, `"livemode":false,"client`, `"client`, 1),
		"connect":         strings.Replace(body, `"data":`, `"account":"acct_123","data":`, 1),
		"context":         strings.Replace(body, `"data":`, `"context":"acct_123","data":`, 1),
		"duplicate":       strings.Replace(body, `"livemode":false`, `"livemode":true,"livemode":false`, 1),
		"case alias":      strings.Replace(body, `"amount_total"`, `"AMOUNT_TOTAL":1,"amount_total"`, 1),
		"escaped alias":   strings.Replace(body, `"amount_total"`, `"\u0061mount_total":1,"amount_total"`, 1),
		"nested":          strings.Replace(body, `"data":`, `"extra":[{"x":1,"x":2}],"data":`, 1),
		"wrong version":   strings.Replace(body, sdk.APIVersion, "2020-08-27", 1),
		"wrong object":    strings.Replace(body, `"checkout.session"`, `"customer"`, 1),
		"wrong id":        strings.Replace(body, "cs_test_123", "cs_live_123", 1),
		"missing intent":  strings.Replace(body, `"pi_123"`, "null", 1),
		"live intent":     strings.Replace(body, `"pi_123"`, `{"id":"pi_123","livemode":true}`, 1),
		"unpaid intent":   strings.Replace(body, `"pi_123"`, `{"id":"pi_123","status":"processing"}`, 1),
		"wrong amount":    strings.Replace(body, `"pi_123"`, `{"id":"pi_123","amount":500}`, 1),
		"invalid order":   strings.Replace(body, `"order1"`, "null", 1),
		"missing data":    strings.Replace(body, `"data":`, `"other":`, 1),
		"invalid event":   strings.Replace(body, "evt_checkout1", "wrong", 1),
		"expired paid":    eventJSON("expired", "complete", "paid"),
		"completed open":  eventJSON("completed", "open", "unpaid"),
		"failed paid":     eventJSON("async_payment_failed", "complete", "paid"),
		"success unpaid":  eventJSON("async_payment_succeeded", "complete", "unpaid"),
		"malformed":       body + "!",
	} {
		t.Run(name, func(t *testing.T) {
			rejectWebhook(t, c, signedInput(c, invalid, time.Now()), paykoi.ErrInvalidResponse)
		})
	}
}
