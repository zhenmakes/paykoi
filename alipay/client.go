// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Package alipay supports Alipay desktop website payments in the sandbox.
// Use the sandbox application's RSA private key and Alipay's public key.
package alipay

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

// SandboxGateway is the only endpoint used by this package.
const SandboxGateway = "https://openapi-sandbox.dl.alipaydev.com/gateway.do"

const maxFen = 10_000_000_000

var (
	chinaTime = time.FixedZone("UTC+8", 8*60*60)
	accountID = regexp.MustCompile(`^[0-9]{1,32}$`)
	orderID   = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)

	_ paykoi.Creator        = (*Client)(nil)
	_ paykoi.Querier        = (*Client)(nil)
	_ paykoi.NotifyVerifier = (*Client)(nil)
)

// Config accepts unencrypted RSA keys in PEM or base64 DER format.
type Config struct {
	AppID           string
	SellerID        string // Sandbox merchant's Alipay user ID.
	PrivateKey      string // Application private key, PKCS#1 or PKCS#8.
	AlipayPublicKey string // Alipay public key, PKIX or PKCS#1.
}

// Client is safe for concurrent use. Construct it with New.
type Client struct {
	appID, sellerID string
	privateKey      *rsa.PrivateKey
	publicKey       *rsa.PublicKey
	httpClient      *http.Client
}

// New validates the sandbox credentials locally, without sending a request.
func New(cfg Config) (*Client, error) {
	if !accountID.MatchString(cfg.AppID) || !accountID.MatchString(cfg.SellerID) {
		return nil, fmt.Errorf("%w: app ID and seller ID must be 1-32 digits", paykoi.ErrInvalidRequest)
	}
	priv := parsePrivateKey(cfg.PrivateKey)
	if priv == nil || priv.N.BitLen() < 2048 {
		return nil, fmt.Errorf("%w: expected an RSA application private key of at least 2048 bits", paykoi.ErrInvalidRequest)
	}
	pub := parsePublicKey(cfg.AlipayPublicKey)
	if pub == nil || pub.N.BitLen() < 2048 || pub.Equal(&priv.PublicKey) {
		return nil, fmt.Errorf("%w: expected a separate RSA Alipay public key of at least 2048 bits", paykoi.ErrInvalidRequest)
	}
	return &Client{
		appID: cfg.AppID, sellerID: cfg.SellerID,
		privateKey: priv, publicKey: pub,
		httpClient: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// Create signs an alipay.trade.page.pay redirect locally. The buyer must open
// the URL to start checkout. An optional deadline must be 1 minute to 15 days away.
func (c *Client) Create(ctx context.Context, req paykoi.CreateRequest) (paykoi.Checkout, error) {
	if err := ctx.Err(); err != nil {
		return paykoi.Checkout{}, err
	}
	if !orderID.MatchString(req.OrderID) {
		return paykoi.Checkout{}, fmt.Errorf("%w: invalid order ID", paykoi.ErrInvalidRequest)
	}
	if req.Amount.Currency != paykoi.CNY || req.Amount.Minor < 1 || req.Amount.Minor > maxFen {
		return paykoi.Checkout{}, fmt.Errorf("%w: expected 1 to 10000000000 fen in CNY", paykoi.ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Subject) == "" || !utf8.ValidString(req.Subject) || utf8.RuneCountInString(req.Subject) > 256 ||
		strings.ContainsAny(req.Subject, "/=&") || strings.IndexFunc(req.Subject, unicode.IsControl) >= 0 {
		return paykoi.Checkout{}, fmt.Errorf("%w: invalid subject", paykoi.ErrInvalidRequest)
	}
	if !validURL(req.NotifyURL) || !validURL(req.ReturnURL) {
		return paykoi.Checkout{}, fmt.Errorf("%w: invalid notification or return URL", paykoi.ErrInvalidRequest)
	}
	now := time.Now().In(chinaTime).Truncate(time.Second)
	biz := map[string]string{
		"out_trade_no": req.OrderID,
		"subject":      req.Subject,
		"total_amount": fmt.Sprintf("%d.%02d", req.Amount.Minor/100, req.Amount.Minor%100),
		"product_code": "FAST_INSTANT_TRADE_PAY",
	}
	if !req.ExpiresAt.IsZero() {
		ttl := req.ExpiresAt.Truncate(time.Second).Sub(now)
		if ttl < time.Minute || ttl > 15*24*time.Hour {
			return paykoi.Checkout{}, fmt.Errorf("%w: expiration outside 1 minute to 15 days", paykoi.ErrInvalidRequest)
		}
		biz["time_expire"] = req.ExpiresAt.In(chinaTime).Format(time.DateTime)
	}
	params, err := c.signedForm("alipay.trade.page.pay", now, biz, req.NotifyURL, req.ReturnURL)
	if err != nil {
		return paykoi.Checkout{}, err
	}
	return paykoi.Checkout{RedirectURL: SandboxGateway + "?" + params.Encode()}, nil
}

func validURL(s string) bool {
	if s == "" {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && len(s) <= 256 && (u.Scheme == "https" || u.Scheme == "http") &&
		u.Hostname() != "" && u.User == nil && u.Fragment == "" && !strings.ContainsAny(s, " \r\n\t")
}

func (c *Client) signedForm(method string, now time.Time, biz map[string]string, notifyURL, returnURL string) (url.Values, error) {
	data, err := json.Marshal(biz)
	if err != nil {
		return nil, err
	}
	form := url.Values{
		"app_id": {c.appID}, "method": {method}, "format": {"JSON"},
		"charset": {"utf-8"}, "sign_type": {"RSA2"}, "version": {"1.0"},
		"timestamp": {now.In(chinaTime).Format(time.DateTime)}, "biz_content": {string(data)},
	}
	if notifyURL != "" {
		form.Set("notify_url", notifyURL)
	}
	if returnURL != "" {
		form.Set("return_url", returnURL)
	}
	signature, err := c.sign(canonical(form, false))
	if err != nil {
		return nil, err
	}
	form.Set("sign", signature)
	return form, nil
}
