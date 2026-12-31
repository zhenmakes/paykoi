// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Package alipayisv shows a single-process merchant authorization flow.
// The host authenticates users and supplies a server-side session ID bound
// to the current user and tenant. Never read that ID from the callback URL.
package alipayisv

import (
	"context"
	"crypto/rand"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/zhenmakes/paykoi"
	"github.com/zhenmakes/paykoi/alipay"
)

const lifetime = 5 * time.Minute

type attempt struct {
	state   string
	expires time.Time
	timer   *time.Timer
}

// Flow holds one pending authorization per session. Share it across requests.
// Multiple servers need a shared store with atomic compare-and-delete.
type Flow struct {
	isv         *alipay.ISV
	redirectURI string
	mu          sync.Mutex
	pending     map[string]*attempt
}

// New takes the ISV client and the callback URI registered with Alipay.
func New(isv *alipay.ISV, redirectURI string) *Flow {
	return &Flow{isv: isv, redirectURI: redirectURI, pending: make(map[string]*attempt)}
}

// Begin returns the URL to redirect the merchant to. Starting again
// invalidates the previous link for the same session.
func (f *Flow) Begin(sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", paykoi.ErrInvalidRequest
	}
	state := rand.Text()
	link, err := f.isv.AuthorizationURL(f.redirectURI, state)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if old := f.pending[sessionID]; old != nil {
		old.timer.Stop()
	}
	a := &attempt{state: state, expires: time.Now().Add(lifetime)}
	f.pending[sessionID] = a
	a.timer = time.AfterFunc(lifetime, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		// A stopped timer may already be waiting for the lock.
		if f.pending[sessionID] == a {
			delete(f.pending, sessionID)
		}
	})
	return link, nil
}

// Complete accepts r.URL.RawQuery. Keep the returned grant in protected
// server-side storage for this merchant. Never log the query or tokens.
// If exchange fails, begin a fresh authorization.
func (f *Flow) Complete(ctx context.Context, sessionID, rawQuery string) (alipay.Grant, error) {
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		return alipay.Grant{}, paykoi.ErrInvalidResponse
	}
	code, err := f.consume(sessionID, params)
	if err != nil {
		return alipay.Grant{}, err
	}
	// The attempt is consumed and the lock released before any network I/O.
	return f.isv.Exchange(ctx, code)
}

func (f *Flow) consume(sessionID string, params url.Values) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.pending[sessionID]
	if a == nil || !time.Now().Before(a.expires) {
		return "", paykoi.ErrInvalidResponse
	}
	code, err := f.isv.AuthorizationCode(params, a.state)
	if err != nil {
		return "", err
	}
	delete(f.pending, sessionID)
	a.timer.Stop()
	return code, nil
}

// StartQR uses the grant loaded for the current merchant. Confirm payment
// independently via a verified notification or a lookup before fulfillment.
func StartQR(ctx context.Context, isv *alipay.ISV, grant alipay.Grant, order paykoi.CreateRequest) (paykoi.CheckoutSession, error) {
	merchant, err := isv.Merchant(ctx, grant)
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	return merchant.StartQR(ctx, paykoi.StartRequest{Order: order})
}
