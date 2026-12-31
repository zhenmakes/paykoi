// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhenmakes/paykoi"
)

const (
	tokenMethod      = "alipay.open.auth.token.app"
	grantQueryMethod = "alipay.open.auth.token.app.query"
)

// ErrInvalidGrant indicates a missing, expired, revoked or mismatched grant.
// Alipay can also reject an otherwise current grant with a signed *APIError.
var ErrInvalidGrant = errors.New("alipay: invalid merchant authorization")

// ISVConfig holds the service provider's own app credentials.
// Defaults are Sandbox and V2. Select either AlipayPublicKey or Certificates.
type ISVConfig struct {
	AppID           string
	PrivateKey      string `json:"-"`
	AlipayPublicKey string `json:"-"`
	Protocol        Protocol
	Environment     Environment
	Certificates    *Certificates `json:"-"`
}

func (ISVConfig) String() string       { return "alipay.ISVConfig{redacted}" }
func (cfg ISVConfig) GoString() string { return cfg.String() }

// ISV exchanges application authorization codes and binds merchant clients.
// It has no payment methods and keeps no mutable "current merchant".
type ISV struct{ client *Client }

// NewISV validates credentials locally. It makes no network requests.
func NewISV(cfg ISVConfig) (*ISV, error) {
	opts := Options{Environment: cfg.Environment, Protocol: cfg.Protocol, Certificates: cfg.Certificates}
	c, err := newClient(Config{AppID: cfg.AppID, PrivateKey: cfg.PrivateKey, AlipayPublicKey: cfg.AlipayPublicKey}, opts)
	if err != nil {
		return nil, err
	}
	return &ISV{client: c}, nil
}

// Grant is bound to a single ISV application and merchant. Save both tokens
// explicitly in protected server-side storage. JSON and formatting omit them.
// A zero RefreshExpiresAt means the provider supplied no refresh deadline.
type Grant struct {
	Environment                   Environment
	ISVAppID, AuthAppID, SellerID string
	AppAuthToken                  string `json:"-"`
	AppRefreshToken               string `json:"-"`
	RefreshExpiresAt              time.Time
}

func (Grant) String() string     { return "alipay.Grant{redacted}" }
func (g Grant) GoString() string { return g.String() }

// GrantInfo is Alipay's signed view of an application authorization.
// Status is the provider value. Only "valid" is eligible for binding.
type GrantInfo struct {
	Environment                   Environment
	ISVAppID, AuthAppID, SellerID string
	Status                        string
	AuthStart, AuthEnd            *time.Time
	AuthMethods                   []string
	IsByAppAuth                   *bool
	ExpiresInSeconds              *int64
}

// Exchange consumes one merchant app_auth_code. Use ExchangeAll instead
// when the merchant may authorize more than one app with a single code.
func (s *ISV) Exchange(ctx context.Context, code string) (Grant, error) {
	grants, err := s.ExchangeAll(ctx, code)
	if err != nil {
		return Grant{}, err
	}
	if len(grants) != 1 {
		return Grant{}, fmt.Errorf("%w: multiple grants for a single-merchant exchange", paykoi.ErrUnsupported)
	}
	return grants[0], nil
}

// ExchangeAll accepts flat and tokens-list responses. Validate the callback
// and atomically consume the session state first. Never reuse the code.
func (s *ISV) ExchangeAll(ctx context.Context, code string) ([]Grant, error) {
	if !validAuthorizationValue(code) {
		return nil, fmt.Errorf("%w: invalid application authorization code", paykoi.ErrInvalidRequest)
	}
	return s.tokens(ctx, map[string]string{"grant_type": "authorization_code", "code": code})
}

// Refresh uses the merchant's refresh credential without mutating any client.
// Serialize refreshes per merchant and atomically replace the stored grant.
func (s *ISV) Refresh(ctx context.Context, previous Grant) (Grant, error) {
	if !s.matches(previous) || !validToken(previous.AppRefreshToken) ||
		(!previous.RefreshExpiresAt.IsZero() && !time.Now().Before(previous.RefreshExpiresAt)) {
		return Grant{}, ErrInvalidGrant
	}
	grants, err := s.tokens(ctx, map[string]string{"grant_type": "refresh_token", "refresh_token": previous.AppRefreshToken})
	if err != nil {
		return Grant{}, err
	}
	if len(grants) != 1 || previous.AuthAppID != grants[0].AuthAppID || previous.SellerID != grants[0].SellerID {
		return Grant{}, ErrInvalidGrant
	}
	return grants[0], nil
}

func (s *ISV) matches(g Grant) bool {
	return g.Environment.normalized() == s.client.environment.normalized() &&
		g.ISVAppID == s.client.appID && accountID.MatchString(g.AuthAppID) && accountID.MatchString(g.SellerID)
}

// Tokens also travel in a signed HTTP header (V3) or form field (V2).
// Reject whitespace, control characters and ambiguous parameter separators.
func validToken(token string) bool {
	if len(token) == 0 || len(token) > 1024 {
		return false
	}
	for _, c := range token {
		if c < '!' || c > '~' || c == '&' || c == ',' {
			return false
		}
	}
	return true
}

type tokenDetails struct {
	AuthAppID    string      `json:"auth_app_id"`
	UserID       string      `json:"user_id"`
	Token        string      `json:"app_auth_token"`
	RefreshToken string      `json:"app_refresh_token"`
	RefreshTTL   json.Number `json:"re_expires_in"`
}

func (s *ISV) tokens(ctx context.Context, biz map[string]string) ([]Grant, error) {
	var result struct {
		tokenDetails
		Tokens []json.RawMessage `json:"tokens"`
	}
	started := time.Now().UTC()
	if err := s.client.call(ctx, tokenMethod, biz, &result); err != nil {
		return nil, err
	}
	if len(result.Tokens) == 0 {
		g, err := s.grant(result.tokenDetails, started)
		if err != nil {
			return nil, err
		}
		return []Grant{g}, nil
	}
	grants := make([]Grant, 0, len(result.Tokens))
	seen := make(map[[2]string]bool)
	seenTokens := make(map[string]bool)
	for _, raw := range result.Tokens {
		var details tokenDetails
		if _, err := object(raw); err != nil || json.Unmarshal(raw, &details) != nil {
			return nil, paykoi.ErrInvalidResponse
		}
		g, err := s.grant(details, started)
		if err != nil {
			return nil, err
		}
		key := [2]string{g.AuthAppID, g.SellerID}
		if seen[key] || seenTokens[g.AppAuthToken] {
			return nil, fmt.Errorf("%w: duplicate merchant grant", paykoi.ErrInvalidResponse)
		}
		seen[key], seenTokens[g.AppAuthToken] = true, true
		grants = append(grants, g)
	}
	// A compatibility response may mirror the same grant at the top level.
	// Never pick an arbitrary credential if the two representations disagree.
	if result.tokenDetails != (tokenDetails{}) {
		flat, err := s.grant(result.tokenDetails, started)
		if err != nil || len(grants) != 1 || flat != grants[0] {
			return nil, paykoi.ErrInvalidResponse
		}
	}
	return grants, nil
}

func (s *ISV) grant(result tokenDetails, started time.Time) (Grant, error) {
	g := Grant{
		Environment: s.client.environment,
		ISVAppID:    s.client.appID, AuthAppID: result.AuthAppID, SellerID: result.UserID,
		AppAuthToken: result.Token, AppRefreshToken: result.RefreshToken,
	}
	if !s.matches(g) || !validToken(g.AppAuthToken) || (g.AppRefreshToken != "" && !validToken(g.AppRefreshToken)) {
		return Grant{}, fmt.Errorf("%w: incomplete merchant grant", paykoi.ErrInvalidResponse)
	}
	// expires_in on exchange is obsolete. re_expires_in applies only to
	// the refresh token and starts at the time of the request.
	if result.RefreshTTL != "" && g.AppRefreshToken != "" {
		seconds, err := secondsValue(result.RefreshTTL)
		if err != nil {
			return Grant{}, err
		}
		g.RefreshExpiresAt = started.Add(time.Duration(seconds) * time.Second)
	}
	return g, nil
}

func secondsValue(v json.Number) (int64, error) {
	n, err := strconv.ParseInt(v.String(), 10, 64)
	if err != nil || n < 0 || n > int64((1<<63-1)/time.Second) {
		return 0, fmt.Errorf("%w: invalid authorization lifetime", paykoi.ErrInvalidResponse)
	}
	return n, nil
}

// QueryGrant checks an app_auth_token using the ISV app itself. The
// authorization query is separate from a delegated trade request.
func (s *ISV) QueryGrant(ctx context.Context, token string) (GrantInfo, error) {
	if !validToken(token) {
		return GrantInfo{}, ErrInvalidGrant
	}
	var result struct {
		AuthAppID   string      `json:"auth_app_id"`
		UserID      string      `json:"user_id"`
		Status      string      `json:"status"`
		AuthStart   string      `json:"auth_start"`
		AuthEnd     string      `json:"auth_end"`
		AuthMethods []string    `json:"auth_methods"`
		ByApp       *bool       `json:"is_by_app_auth"`
		Expires     json.Number `json:"expires_in"`
	}
	if err := s.client.call(ctx, grantQueryMethod, map[string]string{"app_auth_token": token}, &result); err != nil {
		return GrantInfo{}, err
	}
	if strings.TrimSpace(result.Status) == "" || (result.Status == "valid" &&
		(!accountID.MatchString(result.AuthAppID) || !accountID.MatchString(result.UserID))) {
		return GrantInfo{}, fmt.Errorf("%w: incomplete authorization status", paykoi.ErrInvalidResponse)
	}
	start, err := parseTime(result.AuthStart)
	if err != nil {
		return GrantInfo{}, err
	}
	end, err := parseTime(result.AuthEnd)
	if err != nil {
		return GrantInfo{}, err
	}
	if start != nil && end != nil && !start.Before(*end) {
		return GrantInfo{}, paykoi.ErrInvalidResponse
	}
	info := GrantInfo{
		Environment: s.client.environment,
		ISVAppID:    s.client.appID, AuthAppID: result.AuthAppID, SellerID: result.UserID,
		Status: result.Status, AuthStart: start, AuthEnd: end, AuthMethods: result.AuthMethods, IsByAppAuth: result.ByApp,
	}
	if result.Expires != "" {
		seconds, err := secondsValue(result.Expires)
		if err != nil {
			return GrantInfo{}, err
		}
		info.ExpiresInSeconds = &seconds
	}
	return info, nil
}

// Merchant verifies the token's current owner and validity with Alipay, then
// returns an independent client for this merchant. Cache it only for the
// lifetime of this grant. Rebind after token rotation or reauthorization.
func (s *ISV) Merchant(ctx context.Context, g Grant) (*Client, error) {
	if !s.matches(g) {
		return nil, ErrInvalidGrant
	}
	started := time.Now().UTC()
	info, err := s.QueryGrant(ctx, g.AppAuthToken)
	if err != nil {
		return nil, err
	}
	if info.Status != "valid" || info.AuthAppID != g.AuthAppID || info.SellerID != g.SellerID ||
		(info.AuthStart != nil && time.Now().Before(*info.AuthStart)) {
		return nil, ErrInvalidGrant
	}
	var end time.Time
	if info.AuthEnd != nil {
		end = *info.AuthEnd
	}
	if info.ExpiresInSeconds != nil {
		until := started.Add(time.Duration(*info.ExpiresInSeconds) * time.Second)
		if end.IsZero() || until.Before(end) {
			end = until
		}
	}
	if !end.IsZero() && !time.Now().Before(end) {
		return nil, ErrInvalidGrant
	}
	merchant := *s.client
	merchant.authAppID, merchant.sellerID = g.AuthAppID, g.SellerID
	merchant.appAuthToken, merchant.grantEnd = g.AppAuthToken, end
	return &merchant, nil
}

// MerchantNotifications verifies events for a previously bound account.
// It contains no signing key or merchant credentials and cannot submit trades.
type MerchantNotifications struct{ verifier *Client }

// Notifications uses a trusted account saved with an order or subscription.
// Never derive the expected account from callback fields. This local check
// also works for delayed notifications after the authorization expires.
func (s *ISV) Notifications(account paykoi.AccountRef) (*MerchantNotifications, error) {
	c := &Client{
		environment: s.client.environment, certs: s.client.certs,
		appID: s.client.appID, publicKey: s.client.publicKey,
		sellerID: account.MerchantID, authAppID: account.AuthorizedAppID,
	}
	if !accountID.MatchString(c.sellerID) || !accountID.MatchString(c.authAppID) || account != c.account() {
		return nil, fmt.Errorf("%w: invalid merchant notification account", paykoi.ErrInvalidRequest)
	}
	return &MerchantNotifications{verifier: c}, nil
}

// VerifyEvents verifies a trade notification sent to notify_url.
func (n *MerchantNotifications) VerifyEvents(ctx context.Context, in paykoi.WebhookInput) (paykoi.EventBatch, error) {
	return n.verifier.VerifyEvents(ctx, in)
}

// Messages selects the separate application gateway verifier.
func (n *MerchantNotifications) Messages() paykoi.EventVerifier {
	return n.verifier.Messages()
}
