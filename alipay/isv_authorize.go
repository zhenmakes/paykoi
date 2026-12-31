// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto/subtle"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

// AuthorizationURL builds the merchant authorization URL. Pass the
// exact registered callback URI from trusted configuration. Generate a fresh
// random state for each attempt and bind it to the initiating browser session.
func (s *ISV) AuthorizationURL(redirectURI, state string) (string, error) {
	if !validAuthorizationValue(state) || !validAuthorizationRedirect(redirectURI) {
		return "", fmt.Errorf("%w: invalid authorization redirect or state", paykoi.ErrInvalidRequest)
	}
	q := url.Values{
		"app_id":       {s.client.appID},
		"redirect_uri": {redirectURI},
		"state":        {state},
	}
	return s.client.environment.authURL() + "?" + q.Encode(), nil
}

func validAuthorizationValue(v string) bool {
	return len(v) <= 1024 && validAuthorizationText(v)
}

func validAuthorizationText(v string) bool {
	return v != "" && utf8.ValidString(v) && strings.IndexFunc(v, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

func validAuthorizationRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !validAuthorizationText(raw) || u.Hostname() == "" || u.User != nil || strings.ContainsAny(raw, "\\#") {
		return false
	}
	if u.Scheme != "https" {
		host := u.Hostname()
		if u.Scheme != "http" || !(strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()) {
			return false
		}
	}
	// A pre-existing query must not shadow Alipay's callback fields.
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for k, values := range q {
		if len(values) != 1 {
			return false
		}
		switch strings.ToLower(k) {
		case "app_id", "app_auth_code", "state", "error", "error_code":
			return false
		}
	}
	return true
}

// AuthorizationCode checks a decoded callback query before token exchange.
// Use url.ParseQuery on the raw query and reject parsing errors. Load the
// expected state from the initiating session, enforce a short expiry and
// atomically consume it once before exchanging the code. This method stores
// no state. Only the verified exchange response identifies the merchant.
func (s *ISV) AuthorizationCode(params url.Values, expectedState string) (string, error) {
	if !validAuthorizationValue(expectedState) {
		return "", fmt.Errorf("%w: invalid expected state", paykoi.ErrInvalidRequest)
	}
	for _, values := range params {
		if len(values) != 1 {
			return "", fmt.Errorf("%w: ambiguous authorization callback", paykoi.ErrInvalidResponse)
		}
	}
	code := params.Get("app_auth_code")
	if params.Has("error") || params.Has("error_code") || params.Get("app_id") != s.client.appID ||
		subtle.ConstantTimeCompare([]byte(params.Get("state")), []byte(expectedState)) != 1 ||
		!validAuthorizationValue(code) {
		return "", fmt.Errorf("%w: invalid authorization callback", paykoi.ErrInvalidResponse)
	}
	return code, nil
}
