// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Package alipay supports direct and delegated Alipay transactions.
// Clients default to the sandbox. Production must be selected explicitly.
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

// Protocol selects the protocol for server-side trades and app authorization.
// Page, WAP, App and trade notifications use V2 forms in both modes.
type Protocol string

const (
	V2 Protocol = "v2"
	V3 Protocol = "v3"
)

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
	SellerID        string // Merchant's Alipay user ID.
	PrivateKey      string // Application private key, PKCS#1 or PKCS#8.
	AlipayPublicKey string // Alipay public key. Leave empty in certificate mode.
}

func (Config) String() string       { return "alipay.Config{redacted}" }
func (cfg Config) GoString() string { return cfg.String() }

// Client is safe for concurrent use. Construct a direct client with New
// or bind a delegated one with ISV.Merchant.
type Client struct {
	environment             Environment
	certs                   *certificateStore
	protocol                Protocol
	appID, sellerID         string
	authAppID, appAuthToken string
	grantEnd                time.Time
	privateKey              *rsa.PrivateKey
	publicKey               *rsa.PublicKey
	httpClient              *http.Client
}

// Avoid printing private fields, in particular the delegated access token.
func (Client) String() string     { return "alipay.Client{redacted}" }
func (c Client) GoString() string { return c.String() }

// New creates a sandbox client using V2, preserving the original API.
func New(cfg Config) (*Client, error) {
	return NewWithProtocol(cfg, V2)
}

// NewWithProtocol creates a sandbox client using the specified protocol.
func NewWithProtocol(cfg Config, protocol Protocol) (*Client, error) {
	if protocol == "" {
		return nil, fmt.Errorf("%w: expected v2 or v3", paykoi.ErrInvalidRequest)
	}
	return NewWithOptions(cfg, Options{Protocol: protocol})
}

// NewWithOptions validates direct merchant credentials and certificates locally.
// It never retries a request in another environment or protocol.
func NewWithOptions(cfg Config, opts Options) (*Client, error) {
	if !accountID.MatchString(cfg.SellerID) {
		return nil, fmt.Errorf("%w: expected a merchant UID", paykoi.ErrInvalidRequest)
	}
	return newClient(cfg, opts)
}

// Only the private authorization client of an ISV may have no seller.
func newClient(cfg Config, opts Options) (*Client, error) {
	env := opts.Environment.normalized()
	if env != Sandbox && env != Production {
		return nil, fmt.Errorf("%w: expected sandbox or production", paykoi.ErrInvalidRequest)
	}
	protocol := opts.Protocol
	if protocol == "" {
		protocol = V2
	}
	if protocol != V2 && protocol != V3 {
		return nil, fmt.Errorf("%w: expected v2 or v3", paykoi.ErrInvalidRequest)
	}
	if !accountID.MatchString(cfg.AppID) {
		return nil, fmt.Errorf("%w: app ID must be 1-32 digits", paykoi.ErrInvalidRequest)
	}
	priv := parsePrivateKey(cfg.PrivateKey)
	if priv == nil || priv.N.BitLen() < 2048 {
		return nil, fmt.Errorf("%w: expected an RSA application private key of at least 2048 bits", paykoi.ErrInvalidRequest)
	}
	c := &Client{
		protocol: protocol, environment: env,
		appID: cfg.AppID, sellerID: cfg.SellerID,
		privateKey: priv,
		httpClient: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if opts.Certificates != nil {
		if cfg.AlipayPublicKey != "" {
			return nil, fmt.Errorf("%w: choose either AlipayPublicKey or Certificates", paykoi.ErrInvalidRequest)
		}
		c.certs = &certificateStore{}
		if err := c.ReloadCertificates(*opts.Certificates); err != nil {
			return nil, err
		}
	} else {
		pub := parsePublicKey(cfg.AlipayPublicKey)
		if pub == nil || pub.N.BitLen() < 2048 || pub.Equal(&priv.PublicKey) {
			return nil, fmt.Errorf("%w: expected a separate RSA Alipay public key of at least 2048 bits", paykoi.ErrInvalidRequest)
		}
		c.publicKey = pub
	}
	return c, nil
}

// Create signs an alipay.trade.page.pay redirect locally. The buyer must open
// the URL to start checkout. An optional deadline must be 1 minute to 15 days away.
func (c *Client) Create(ctx context.Context, req paykoi.CreateRequest) (paykoi.Checkout, error) {
	redirect, err := c.desktop(ctx, paykoi.StartRequest{Order: req})
	if err != nil {
		return paykoi.Checkout{}, err
	}
	return paykoi.Checkout{RedirectURL: redirect.URL}, nil
}

// checkoutParams validates the fields shared by web, app and QR checkouts.
// Each product supplies its own product_code if needed.
func checkoutParams(req paykoi.CreateRequest, now time.Time) (map[string]string, error) {
	if !orderID.MatchString(req.OrderID) {
		return nil, fmt.Errorf("%w: invalid order ID", paykoi.ErrInvalidRequest)
	}
	if req.Amount.Currency != paykoi.CNY || req.Amount.Minor < 1 || req.Amount.Minor > maxFen {
		return nil, fmt.Errorf("%w: expected 1 to 10000000000 fen in CNY", paykoi.ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Subject) == "" || !utf8.ValidString(req.Subject) || utf8.RuneCountInString(req.Subject) > 256 ||
		strings.ContainsAny(req.Subject, "/=&") || strings.IndexFunc(req.Subject, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("%w: invalid subject", paykoi.ErrInvalidRequest)
	}
	if !validURL(req.NotifyURL) || !validURL(req.ReturnURL) {
		return nil, fmt.Errorf("%w: invalid notification or return URL", paykoi.ErrInvalidRequest)
	}
	biz := map[string]string{
		"out_trade_no": req.OrderID,
		"subject":      req.Subject,
		"total_amount": formatFen(req.Amount.Minor),
	}
	if !req.ExpiresAt.IsZero() {
		ttl := req.ExpiresAt.Truncate(time.Second).Sub(now.Truncate(time.Second))
		if ttl < time.Minute || ttl > 15*24*time.Hour {
			return nil, fmt.Errorf("%w: expiration outside 1 minute to 15 days", paykoi.ErrInvalidRequest)
		}
		biz["time_expire"] = req.ExpiresAt.In(chinaTime).Format(time.DateTime)
	}
	return biz, nil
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
	if c.appAuthToken != "" {
		form.Set("app_auth_token", c.appAuthToken)
	}
	if c.certs != nil {
		certs, err := c.certs.forSigning(now)
		if err != nil {
			return nil, err
		}
		form.Set("app_cert_sn", certs.appSN)
		form.Set("alipay_root_cert_sn", certs.rootSN)
	}
	signature, err := c.sign(canonical(form, false))
	if err != nil {
		return nil, err
	}
	form.Set("sign", signature)
	return form, nil
}
