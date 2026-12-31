// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package stripe

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

// All requests run through the in-process fake, including live-mode fixtures.
func liveFixture(body string) string {
	return strings.NewReplacer("cs_test_", "cs_live_", `"livemode":false`, `"livemode":true`).Replace(body)
}

func TestLiveCheckout(t *testing.T) {
	ctx := t.Context()
	req := orderRequest()
	body := liveFixture(sessionBody(req))
	c := clientForMode(t, true, func(r *http.Request) (*http.Response, error) {
		return reply(body), nil
	})
	expected := paykoi.AccountRef{Provider: "stripe", Environment: "live"}
	s, err := c.Start(ctx, req)
	if err != nil || s.SessionID != liveFixture(sessionID) || s.Account != expected || s.Next != (paykoi.Redirect{URL: liveFixture(sessionURL)}) {
		t.Fatalf("live start: %v", err)
	}
	resumed, err := c.Resume(ctx, s.SessionID, req.Order)
	if err != nil || resumed.Account != expected || resumed.Next != s.Next {
		t.Fatalf("live resume: %v", err)
	}
	for _, intent := range []string{
		`"pi_123"`,
		`{"id":"pi_123","object":"payment_intent","livemode":true,"status":"succeeded","amount_received":1234}`,
	} {
		body = strings.NewReplacer(`"open"`, `"complete"`, `"unpaid"`, `"paid"`, "null", intent).Replace(liveFixture(sessionBody(req)))
		p, err := c.LookupSession(ctx, s.SessionID)
		if err != nil || p.Account != expected || p.State != paykoi.PaymentPaid || p.Ref.PaymentID != "pi_123" {
			t.Fatalf("live lookup: %v", err)
		}
	}
	ev := liveFixture(eventJSON("completed", "complete", "paid"))
	input := signedInput(c, ev, time.Now())
	got, err := c.VerifyCheckoutEvent(ctx, input)
	if err != nil || got.SessionID != "cs_live_123" || got.Payment.Account != expected || got.Payment.State != paykoi.PaymentPaid {
		t.Fatalf("live event: %v", err)
	}
	batch, err := c.VerifyEvents(ctx, input)
	if err != nil || len(batch.Events) != 1 || batch.Events[0].Account != expected {
		t.Fatalf("live event environment: %v", err)
	}
}

func TestLiveIsolation(t *testing.T) {
	ctx := t.Context()
	req := orderRequest()
	c := clientForMode(t, true, nil)
	if _, err := c.LookupSession(ctx, sessionID); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("live client accepted a sandbox session ID")
	}
	insecure := req
	insecure.Order.ReturnURL = "http://localhost:8080/orders"
	if _, err := c.Start(ctx, insecure); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("live checkout allowed HTTP")
	}
	open := liveFixture(sessionBody(req))
	for _, body := range []string{
		sessionBody(req),
		strings.Replace(open, `"livemode":true`, `"livemode":false`, 1),
		strings.Replace(open, `"livemode":true,`, "", 1),
		strings.Replace(open, liveFixture(sessionID), sessionID, 1),
		strings.Replace(open, liveFixture(sessionURL), sessionURL, 1),
	} {
		live := clientForMode(t, true, func(*http.Request) (*http.Response, error) { return reply(body), nil })
		if got, err := live.Start(ctx, req); !errors.Is(err, paykoi.ErrInvalidResponse) || got.Next != nil {
			t.Fatal("live client accepted inconsistent session or redirect")
		}
	}
	ev := liveFixture(eventJSON("completed", "complete", "paid"))
	for _, body := range []string{
		eventJSON("completed", "complete", "paid"),
		strings.Replace(ev, `"livemode":true`, `"livemode":false`, 1),
		strings.Replace(ev, `"livemode":true,"client`, `"livemode":false,"client`, 1),
		strings.Replace(ev, "cs_live_", "cs_test_", 1),
	} {
		rejectWebhook(t, c, signedInput(c, body, time.Now()), paykoi.ErrInvalidResponse)
	}
}

func TestExpandedIntentIsolation(t *testing.T) {
	for _, live := range []bool{false, true} {
		wrong := `"livemode":true,`
		id := sessionID
		event := eventJSON("completed", "complete", "paid")
		session := strings.NewReplacer(`"open"`, `"complete"`, `"unpaid"`, `"paid"`, "null", `"pi_123"`).Replace(sessionBody(orderRequest()))
		if live {
			wrong = `"livemode":false,`
			id, event, session = liveFixture(id), liveFixture(event), liveFixture(session)
		}
		for _, mode := range []string{wrong, "", `"livemode":null,`} {
			pi := `{"object":"payment_intent","id":"pi_123",` + mode + `"status":"succeeded","amount_received":1234}`
			body := strings.Replace(session, `"pi_123"`, pi, 1)
			c := clientForMode(t, live, func(*http.Request) (*http.Response, error) { return reply(body), nil })
			if got, err := c.LookupSession(t.Context(), id); !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.PaymentUnknown {
				t.Fatal("inconsistent expanded intent on session")
			}
			pi = strings.Replace(pi, "1234", "299", 1)
			bad := strings.Replace(event, `"pi_123"`, pi, 1)
			rejectWebhook(t, c, signedInput(c, bad, time.Now()), paykoi.ErrInvalidResponse)
		}
	}
}
