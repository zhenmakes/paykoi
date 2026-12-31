// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package stripe

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/stripe/stripe-go/v87"
	"github.com/zhenmakes/paykoi"
	"golang.org/x/text/currency"
)

var _ paykoi.Starter = (*Client)(nil)

var (
	sessionPattern     = regexp.MustCompile(`^cs_(test|live)_[A-Za-z0-9_-]+$`)
	paymentPattern     = regexp.MustCompile(`^pi_[A-Za-z0-9_-]+$`)
	idempotencyPattern = regexp.MustCompile(`^[!-\x7e]{1,255}$`)
)

func (c *Client) validSessionID(id string) bool {
	return len(id) <= 255 && !strings.Contains(id, "_secret_") && sessionPattern.MatchString(id) &&
		strings.HasPrefix(id, "cs_"+c.account().Environment+"_")
}

func validPaymentID(id string) bool {
	return len(id) <= 255 && !strings.Contains(id, "_secret_") && paymentPattern.MatchString(id)
}

func validText(s string, maxChars int) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxChars &&
		strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func validOrderID(id string) bool { return validText(id, 200) }

func (c *Client) validReturnURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, " \\") || !validText(raw, 2048) {
		return false
	}
	return u.Scheme == "https" || (!c.live && u.Scheme == "http" &&
		(u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"))
}

// Stripe represents whole ISK and UGX with two trailing zeroes. Other
// currencies pass through in minor units, including zero-decimal JPY.
func amountFactor(code string) int64 {
	unit, err := currency.ParseISO(code)
	if err != nil || unit.String() != code || code == "XXX" || code == "XTS" {
		return 0
	}
	if code == "ISK" || code == "UGX" {
		return 100
	}
	return 1
}

const maxUnitAmount = 999_999_999_999

func unitAmount(a paykoi.Amount) (int64, bool) {
	factor := amountFactor(a.Currency)
	if factor == 0 || a.Minor <= 0 || a.Minor > maxUnitAmount/factor {
		return 0, false
	}
	return a.Minor * factor, true
}

// Use the caller's random idempotency key as the source of the eight-letter
// suffix. Regenerating it on every attempt would break retries after a restart.
func integrationIdentifier(key string) string {
	hash := sha256.Sum256([]byte("paykoi-checkout:" + key))
	n := binary.BigEndian.Uint64(hash[:])
	var suffix [8]byte
	for i := range suffix {
		suffix[i] = 'a' + byte(n%26)
		n /= 26
	}
	return "paykoi_checkout_" + string(suffix[:])
}

// Start creates a Checkout Session. Supply a unique random
// IdempotencyKey and reuse it with identical parameters on retries.
// ReturnURL is used for success and cancellation. A browser return never
// establishes payment. Register webhook endpoints separately in Stripe.
func (c *Client) Start(ctx context.Context, req paykoi.StartRequest) (paykoi.CheckoutSession, error) {
	o := req.Order
	if o.NotifyURL != "" {
		return paykoi.CheckoutSession{}, fmt.Errorf("%w: per-order Stripe notifications", paykoi.ErrUnsupported)
	}
	amount, ok := unitAmount(o.Amount)
	if c == nil || c.api == nil || !ok || !validOrderID(o.OrderID) || !validText(o.Subject, 250) || !c.validReturnURL(o.ReturnURL) ||
		!idempotencyPattern.MatchString(req.IdempotencyKey) {
		return paykoi.CheckoutSession{}, paykoi.ErrInvalidRequest
	}
	params := &sdk.CheckoutSessionCreateParams{
		Mode:                  sdk.String(string(sdk.CheckoutSessionModePayment)),
		ClientReferenceID:     sdk.String(o.OrderID),
		SuccessURL:            sdk.String(o.ReturnURL),
		CancelURL:             sdk.String(o.ReturnURL),
		IntegrationIdentifier: sdk.String(integrationIdentifier(req.IdempotencyKey)),
		AdaptivePricing:       &sdk.CheckoutSessionCreateAdaptivePricingParams{Enabled: sdk.Bool(false)},
		LineItems: []*sdk.CheckoutSessionCreateLineItemParams{{
			Quantity: sdk.Int64(1),
			PriceData: &sdk.CheckoutSessionCreateLineItemPriceDataParams{
				Currency:    sdk.String(strings.ToLower(o.Amount.Currency)),
				UnitAmount:  sdk.Int64(amount),
				ProductData: &sdk.CheckoutSessionCreateLineItemPriceDataProductDataParams{Name: sdk.String(o.Subject)},
			},
		}},
	}
	params.SetIdempotencyKey(req.IdempotencyKey)
	if !o.ExpiresAt.IsZero() {
		ttl := o.ExpiresAt.Unix() - time.Now().Unix()
		if ttl < 30*60 || ttl > 24*60*60 {
			return paykoi.CheckoutSession{}, fmt.Errorf("%w: expiration outside 30 minutes to 24 hours", paykoi.ErrInvalidRequest)
		}
		params.ExpiresAt = sdk.Int64(o.ExpiresAt.Unix())
	}
	if err := ctx.Err(); err != nil {
		return paykoi.CheckoutSession{}, err
	}
	s, err := c.api.V1CheckoutSessions.Create(ctx, params)
	if err = c.checkResponse(s, err); err != nil {
		return paykoi.CheckoutSession{}, err
	}
	return c.checkout(s, o)
}

// Resume retrieves the existing redirect without creating another session.
// The caller must provide the original order ID, amount and any deadline.
func (c *Client) Resume(ctx context.Context, sessionID string, order paykoi.CreateRequest) (paykoi.CheckoutSession, error) {
	if _, ok := unitAmount(order.Amount); !ok || !validOrderID(order.OrderID) {
		return paykoi.CheckoutSession{}, paykoi.ErrInvalidRequest
	}
	s, err := c.retrieve(ctx, sessionID)
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	return c.checkout(s, order)
}

func (c *Client) checkout(s *sdk.CheckoutSession, order paykoi.CreateRequest) (paykoi.CheckoutSession, error) {
	p, err := c.sessionSnapshot(s)
	if err != nil || p.Ref.OrderID != order.OrderID || p.Amount != order.Amount ||
		s.Status != sdk.CheckoutSessionStatusOpen || s.PaymentStatus != sdk.CheckoutSessionPaymentStatusUnpaid {
		return paykoi.CheckoutSession{}, paykoi.ErrInvalidResponse
	}
	expires := time.Unix(s.ExpiresAt, 0).UTC()
	now := time.Now()
	// Use Stripe's creation timestamp for the default 24-hour lifetime,
	// avoiding clock skew between the merchant and Stripe.
	created := now
	if s.Created > 0 {
		created = time.Unix(s.Created, 0)
	}
	if !expires.After(now) || expires.After(created.Add(24*time.Hour)) ||
		(!order.ExpiresAt.IsZero() && expires.After(order.ExpiresAt)) {
		return paykoi.CheckoutSession{}, paykoi.ErrInvalidResponse
	}
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "https" || u.Host != "checkout.stripe.com" || u.User != nil ||
		(u.Path != "/c/pay/"+s.ID && u.Path != "/pay/"+s.ID) ||
		strings.ContainsAny(s.URL, " \\") || strings.IndexFunc(s.URL, unicode.IsControl) >= 0 {
		return paykoi.CheckoutSession{}, paykoi.ErrInvalidResponse
	}
	return paykoi.CheckoutSession{
		Account: p.Account, Ref: p.Ref, SessionID: s.ID, ExpiresAt: &expires,
		Next: paykoi.Redirect{URL: s.URL},
	}, nil
}

func (c *Client) retrieve(ctx context.Context, id string) (*sdk.CheckoutSession, error) {
	if c == nil || c.api == nil || !c.validSessionID(id) {
		return nil, paykoi.ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, err := c.api.V1CheckoutSessions.Retrieve(ctx, id, nil)
	if err = c.checkResponse(s, err); err != nil {
		return nil, err
	}
	if s.ID != id {
		return nil, paykoi.ErrInvalidResponse
	}
	return s, nil
}

// LookupSession retrieves a Checkout Session in the configured environment.
// Match the returned order ID and amount against the saved order before
// fulfillment. A completed session can still be waiting for payment.
func (c *Client) LookupSession(ctx context.Context, sessionID string) (paykoi.PaymentSnapshot, error) {
	s, err := c.retrieve(ctx, sessionID)
	if err != nil {
		return paykoi.PaymentSnapshot{Account: c.account(), State: paykoi.PaymentUnknown}, err
	}
	return c.sessionSnapshot(s)
}

// The caller authenticates the API response or event and checks that it
// explicitly declares the expected mode before using the decoded session.
func (c *Client) sessionSnapshot(s *sdk.CheckoutSession) (paykoi.PaymentSnapshot, error) {
	unknown := paykoi.PaymentSnapshot{Account: c.account(), State: paykoi.PaymentUnknown}
	if s == nil || s.Livemode != c.live || s.Object != "checkout.session" || s.Mode != sdk.CheckoutSessionModePayment ||
		!c.validSessionID(s.ID) || !validOrderID(s.ClientReferenceID) || s.Status == "" || s.PaymentStatus == "" ||
		(s.AdaptivePricing != nil && s.AdaptivePricing.Enabled) {
		return unknown, paykoi.ErrInvalidResponse
	}
	code := strings.ToUpper(string(s.Currency))
	factor := amountFactor(code)
	if factor == 0 || strings.ToLower(code) != string(s.Currency) || s.AmountTotal <= 0 ||
		s.AmountTotal > maxUnitAmount || s.AmountTotal%factor != 0 {
		return unknown, paykoi.ErrInvalidResponse
	}
	p := paykoi.PaymentSnapshot{
		Account: c.account(), Ref: paykoi.PaymentRef{OrderID: s.ClientReferenceID},
		State: paykoi.PaymentUnknown, RawStatus: string(s.Status), RawSubStatus: string(s.PaymentStatus),
		Amount: paykoi.Amount{Minor: s.AmountTotal / factor, Currency: code},
	}
	if pi := s.PaymentIntent; pi != nil {
		if !validPaymentID(pi.ID) || pi.OnBehalfOf != nil || pi.TransferData != nil ||
			(pi.Object != "" && (pi.Object != "payment_intent" || pi.Livemode != c.live)) ||
			(pi.Currency != "" && pi.Currency != s.Currency) || (pi.Amount != 0 && pi.Amount != s.AmountTotal) ||
			(s.PaymentStatus != sdk.CheckoutSessionPaymentStatusPaid && (pi.Status == sdk.PaymentIntentStatusSucceeded || pi.AmountReceived != 0)) {
			return unknown, paykoi.ErrInvalidResponse
		}
		p.Ref.PaymentID = pi.ID
	}
	switch s.PaymentStatus {
	case sdk.CheckoutSessionPaymentStatusPaid:
		pi := s.PaymentIntent
		if s.Status != sdk.CheckoutSessionStatusComplete || pi == nil ||
			(pi.Status != "" && pi.Status != sdk.PaymentIntentStatusSucceeded) ||
			((pi.Object != "" || pi.AmountReceived != 0) && pi.AmountReceived != s.AmountTotal) {
			return unknown, paykoi.ErrInvalidResponse
		}
		p.State = paykoi.PaymentPaid
	case sdk.CheckoutSessionPaymentStatusUnpaid:
		switch s.Status {
		case sdk.CheckoutSessionStatusOpen, sdk.CheckoutSessionStatusComplete:
			p.State = paykoi.PaymentPending
		case sdk.CheckoutSessionStatusExpired:
			p.State = paykoi.PaymentClosed
		}
	}
	return p, nil
}
