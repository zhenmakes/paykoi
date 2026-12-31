// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

func TestISVAuthorizationURL(t *testing.T) {
	s := &ISV{client: &Client{appID: "12345"}}
	const state = "session-secret+/="
	for _, redirect := range []string{
		"https://merchant.example/isv?org=42&ref=a%2Bb",
		"https://merchant.example/isv?ref=" + strings.Repeat("x", 1024),
		"http://127.0.0.1:8080/isv",
		"http://[::1]:8080/isv",
		"http://localhost:8080/isv",
	} {
		link, err := s.AuthorizationURL(redirect, state)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(link)
		if err != nil || u.Scheme != "https" || u.Host != "openauth.alipaydev.com" ||
			u.User != nil || u.Path != "/oauth2/appToAppAuth.htm" || u.Fragment != "" {
			t.Fatal("unexpected sandbox authorization endpoint")
		}
		q, err := url.ParseQuery(u.RawQuery)
		if err != nil || len(q) != 3 || q.Get("app_id") != "12345" ||
			q.Get("redirect_uri") != redirect || q.Get("state") != state {
			t.Fatal("expected an unmodified callback and a separate state parameter")
		}
	}

	const callback = "https://merchant.example/callback"
	for _, redirect := range []string{
		"", "/relative", "//host/path", "javascript:void(0)", "https:///path", "http://merchant.example/cb",
		"http://localhost.example/cb", "https://secret@merchant.example/cb", callback + "#fragment",
		callback + "?org=%zz", callback + "?org=1&org=2", callback + "?app_id=12345",
		callback + "?%73tate=secret", callback + "?org=1&app_auth_code=secret",
		callback + "?error=secret", callback + "?error_code=secret",
	} {
		link, err := s.AuthorizationURL(redirect, state)
		if link != "" || !errors.Is(err, paykoi.ErrInvalidRequest) || strings.Contains(err.Error(), "secret") {
			t.Error("expected a redacted callback configuration error")
		}
	}
	for _, invalid := range []string{"", " ", "\tsecret", "\xff", strings.Repeat("x", 1025)} {
		link, err := s.AuthorizationURL(callback, invalid)
		if link != "" || !errors.Is(err, paykoi.ErrInvalidRequest) || strings.Contains(err.Error(), "secret") {
			t.Error("expected a redacted state configuration error")
		}
	}
}

func TestISVAuthorizationCode(t *testing.T) {
	s := &ISV{client: &Client{appID: "12345"}}
	const state = "session-secret+/="
	const code = "secret-code"
	params := func() url.Values {
		return url.Values{
			"app_id": {"12345"}, "state": {state}, "app_auth_code": {code},
			"org": {"42"}, "user_id": {"untrusted"}, "auth_app_id": {"untrusted"},
		}
	}
	if got, err := s.AuthorizationCode(params(), state); err != nil || got != code {
		t.Fatal("expected the merchant authorization code")
	}
	if got, err := s.AuthorizationCode(params(), ""); got != "" || !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("accepted missing session state")
	}
	reject := func(q url.Values, expected string) {
		t.Helper()
		got, err := s.AuthorizationCode(q, expected)
		if got != "" || !errors.Is(err, paykoi.ErrInvalidResponse) || strings.Contains(err.Error(), "secret") {
			t.Error("expected a redacted callback error and no code")
		}
	}
	reject(nil, state)
	reject(params(), "different-session-secret")
	oversized := params()
	oversized.Set("app_auth_code", strings.Repeat("x", 1025))
	reject(oversized, state)
	for _, key := range []string{"app_id", "state", "app_auth_code"} {
		q := params()
		q.Add(key, q.Get(key))
		reject(q, state)
		q.Del(key)
		reject(q, state)
	}
	for key, value := range map[string]string{
		"app_id": "999", "state": "", "app_auth_code": "secret\n", "error": "access_denied", "error_code": "secret",
	} {
		q := params()
		q.Set(key, value)
		reject(q, state)
	}
}
