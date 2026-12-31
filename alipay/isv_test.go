// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

const (
	grantIDs      = `"auth_app_id":"23456","user_id":"67890"`
	grantResponse = grantIDs + `,"app_auth_token":"auth+A/1=","app_refresh_token":"refresh-A","expires_in":"0","re_expires_in":3600`
	grantStatus   = grantIDs + `,"status":"valid","auth_start":"2020-01-01 00:00:00","auth_end":"2099-01-01 00:00:00","expires_in":"7200","auth_methods":["alipay.trade.query"],"is_by_app_auth":true`
)

func newTestISV(t *testing.T, protocol Protocol) (*ISV, *rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	app, provider := newKey(t), newKey(t)
	keys := testConfig(app, provider)
	s, err := NewISV(ISVConfig{AppID: keys.AppID, PrivateKey: keys.PrivateKey, AlipayPublicKey: keys.AlipayPublicKey, Protocol: protocol})
	if err != nil {
		t.Fatal(err)
	}
	return s, app, provider
}

func TestGrantLifecycle(t *testing.T) {
	for _, proto := range []Protocol{V2, V3} {
		t.Run(string(proto), func(t *testing.T) {
			s, app, provider := newTestISV(t, proto)
			const authBody = `{"code":"one-time","grant_type":"authorization_code"}`
			const refreshBody = `{"grant_type":"refresh_token","refresh_token":"refresh-A"}`
			const queryBody = `{"app_auth_token":"auth+A/1="}`
			steps := []struct{ method, body, reply string }{
				{tokenMethod, authBody, grantResponse},
				{grantQueryMethod, queryBody, grantStatus},
				{grantQueryMethod, queryBody, grantStatus},
				{tokenMethod, refreshBody, grantIDs + `,"app_auth_token":"auth-B","app_refresh_token":"refresh-B","re_expires_in":"60"`},
				{grantQueryMethod, `{"app_auth_token":"auth-B"}`, grantStatus},
			}
			s.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if len(steps) == 0 || r.Header.Get("Alipay-App-Auth-Token") != "" {
					t.Fatal("unexpected delegated authorization call")
				}
				step := steps[0]
				steps = steps[1:]
				if proto == V2 {
					if r.Method != "POST" || r.URL.String() != SandboxGateway || r.ParseForm() != nil ||
						r.PostForm.Get("biz_content") != step.body || r.PostForm.Has("app_auth_token") {
						t.Fatalf("unexpected V2 payload for %s", step.method)
					}
					checkRequest(t, r.PostForm, app, step.method, "")
					raw := `{"code":"10000",` + step.reply + `}`
					key := strings.ReplaceAll(step.method, ".", "_") + "_response"
					data := `{"` + key + `":` + raw + `,"sign":"` + signText(t, provider, raw) + `"}`
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
				}
				path, verb, body := "/v3/alipay/open/auth/token/app", "POST", step.body
				if step.method == grantQueryMethod {
					path += "/query?app_auth_token="
					if step.body == queryBody {
						path += "auth%2BA%2F1%3D"
					} else {
						path += "auth-B"
					}
					verb, body = "GET", ""
				}
				wire, err := io.ReadAll(r.Body)
				if err != nil || string(wire) != body || r.URL.RequestURI() != path || r.URL.Host != "openapi-sandbox.dl.alipaydev.com" || r.Method != verb {
					t.Fatalf("wrong V3 method, URI or body for %s", step.method)
				}
				auth, sig, ok := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "ALIPAY-SHA256withRSA "), ",sign=")
				if !ok || !strings.HasPrefix(auth, "app_id=12345,nonce=") ||
					sig != signText(t, app, auth+"\n"+verb+"\n"+path+"\n"+body+"\n") {
					t.Fatal("incorrect V3 authorization signature")
				}
				return v3Response(t, provider, 200, "{"+step.reply+"}"), nil
			})
			ctx := t.Context()
			params := url.Values{"app_id": {"12345"}, "app_auth_code": {"one-time"}, "state": {"sessionState"}}
			code, err := s.AuthorizationCode(params, "sessionState")
			if err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			g, err := s.Exchange(ctx, code)
			if err != nil || g.ISVAppID != "12345" || g.AuthAppID != "23456" || g.SellerID != "67890" ||
				g.AppAuthToken != "auth+A/1=" || g.AppRefreshToken != "refresh-A" || g.RefreshExpiresAt.Before(started.Add(time.Hour)) ||
				g.RefreshExpiresAt.After(time.Now().Add(time.Hour)) {
				t.Fatalf("invalid exchange: %v", err)
			}
			info, err := s.QueryGrant(ctx, g.AppAuthToken)
			if err != nil || info.Status != "valid" || info.AuthStart == nil || info.AuthStart.Format(time.RFC3339) != "2019-12-31T16:00:00Z" ||
				info.AuthEnd == nil || info.ExpiresInSeconds == nil || *info.ExpiresInSeconds != 7200 ||
				info.IsByAppAuth == nil || !*info.IsByAppAuth || len(info.AuthMethods) != 1 || info.AuthMethods[0] != "alipay.trade.query" {
				t.Fatalf("unexpected grant info: %v", err)
			}
			original, err := s.Merchant(ctx, g)
			if err != nil || original.grantEnd.Before(started.Add(2*time.Hour)) || original.grantEnd.After(time.Now().Add(2*time.Hour)) {
				t.Fatalf("initial binding: %v", err)
			}
			next, err := s.Refresh(ctx, g)
			if err != nil || next.AppAuthToken != "auth-B" || next.AppRefreshToken != "refresh-B" || next.RefreshExpiresAt.Before(started.Add(time.Minute)) {
				t.Fatalf("token rotation: %v", err)
			}
			current, err := s.Merchant(ctx, next)
			if err != nil || current == original || s.client.appAuthToken != "" || s.client.sellerID != "" ||
				current.appAuthToken != next.AppAuthToken || original.appAuthToken != g.AppAuthToken || current.account() != original.account() || len(steps) != 0 {
				t.Fatalf("non-isolated binding: %v", err)
			}
		})
	}
}

func TestGrantLists(t *testing.T) {
	c, expect := operationClient(t)
	c.sellerID = ""
	s := &ISV{client: c}
	ctx := t.Context()
	const first = `{` + grantResponse + `}`
	const other = `{"auth_app_id":"23457","user_id":"67891","app_auth_token":"auth-B"}`
	const batch = `"tokens":[` + first + `,` + other + `]`
	const exchange = `{"code":"one-time","grant_type":"authorization_code"}`
	const refresh = `{"grant_type":"refresh_token","refresh_token":"refresh-A"}`
	queue := func(biz, fields string) {
		expect(operationStep{method: tokenMethod, biz: biz, response: `{"code":"10000",` + fields + `}`})
	}
	for _, fields := range []string{`"tokens":[` + first + `]`, grantResponse + `,"tokens":[` + first + `]`} {
		queue(exchange, fields)
		g, err := s.Exchange(ctx, "one-time")
		if err != nil || g.AppAuthToken != "auth+A/1=" || g.AppRefreshToken != "refresh-A" || g.RefreshExpiresAt.IsZero() {
			t.Fatalf("single grant list: %v", err)
		}
	}
	queue(exchange, batch)
	grants, err := s.ExchangeAll(ctx, "one-time")
	if err != nil || len(grants) != 2 || grants[0].AuthAppID != "23456" || grants[0].SellerID != "67890" ||
		grants[1].AuthAppID != "23457" || grants[1].SellerID != "67891" || grants[1].AppAuthToken != "auth-B" || grants[1].AppRefreshToken != "" {
		t.Fatalf("batch grant exchange: %v", err)
	}
	queue(exchange, batch)
	if g, err := s.Exchange(ctx, "one-time"); !errors.Is(err, paykoi.ErrUnsupported) || g != (Grant{}) {
		t.Fatal("silently selected one merchant")
	}
	for _, fields := range []string{batch, `"tokens":[` + other + `]`} {
		queue(refresh, fields)
		if g, err := s.Refresh(ctx, grants[0]); !errors.Is(err, ErrInvalidGrant) || g != (Grant{}) {
			t.Fatal("accepted a different or additional merchant on refresh")
		}
	}
	for _, fields := range []string{
		`"tokens":[` + first + `,{}]`,
		`"tokens":[` + first + `,{"user_id":"123",` + grantResponse + `}]`,
		strings.Replace(batch, "auth-B", "auth+A/1=", 1),
		strings.Replace(batch, other, strings.Replace(first, "auth+A/1=", "auth-B", 1), 1),
		grantResponse + `,"tokens":[` + other + `]`,
	} {
		queue(exchange, fields)
		if got, err := s.ExchangeAll(ctx, "one-time"); !errors.Is(err, paykoi.ErrInvalidResponse) || got != nil {
			t.Fatalf("accepted ambiguous or partial grant list: %v", err)
		}
	}
}

func TestGrantFailures(t *testing.T) {
	c, expect := operationClient(t)
	c.sellerID = ""
	s := &ISV{client: c}
	ctx := t.Context()
	g := Grant{ISVAppID: "12345", AuthAppID: "23456", SellerID: "67890", AppAuthToken: "token", AppRefreshToken: "refresh"}
	const exchange = `{"code":"one-time","grant_type":"authorization_code"}`
	for _, fields := range []string{
		grantIDs, `"app_auth_token":"token","user_id":"67890"`,
		grantIDs + `,"app_auth_token":"x\ny"`, grantIDs + `,"app_auth_token":"token","app_refresh_token":"refresh","re_expires_in":"-1"`,
		grantIDs + `,"app_auth_token":"token","app_refresh_token":"refresh","re_expires_in":"99999999999999999"`,
		grantResponse + `,"app_id":"88888"`,
	} {
		expect(operationStep{method: tokenMethod, biz: exchange, response: `{"code":"10000",` + fields + `}`})
		if got, err := s.Exchange(ctx, "one-time"); !errors.Is(err, paykoi.ErrInvalidResponse) || got != (Grant{}) {
			t.Fatalf("accepted invalid grant: %v", err)
		}
	}
	expect(operationStep{method: tokenMethod, biz: exchange, response: `{"code":"10000","tokens":[{}]}`})
	if _, err := s.Exchange(ctx, "one-time"); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Fatal("empty grant accepted")
	}
	expect(operationStep{method: tokenMethod, biz: exchange, response: `{"code":"10000",` + grantResponse + `}`, tamper: true})
	if _, err := s.Exchange(ctx, "one-time"); !errors.Is(err, paykoi.ErrInvalidSignature) {
		t.Fatal("unsigned grant accepted")
	}
	expect(operationStep{method: tokenMethod, biz: `{"grant_type":"refresh_token","refresh_token":"refresh"}`, response: `{"code":"10000",` + strings.Replace(grantResponse, "67890", "67899", 1) + `}`})
	if next, err := s.Refresh(ctx, g); !errors.Is(err, ErrInvalidGrant) || next != (Grant{}) {
		t.Fatal("accepted seller change on refresh")
	}
	for _, fields := range []string{
		`"status":"invalid"`, grantIDs + `,"status":"unknown"`,
		strings.Replace(grantStatus, "67890", "67899", 1), strings.Replace(grantStatus, "23456", "23457", 1),
		grantIDs + `,"status":"valid","auth_end":"2020-01-01 00:00:00"`,
		grantIDs + `,"status":"valid","auth_start":"2099-01-01 00:00:00"`,
		grantIDs + `,"status":"valid","expires_in":0`,
	} {
		expect(operationStep{method: grantQueryMethod, biz: `{"app_auth_token":"token"}`, response: `{"code":"10000",` + fields + `}`})
		if m, err := s.Merchant(ctx, g); m != nil || !errors.Is(err, ErrInvalidGrant) {
			t.Fatalf("bound inactive or unrelated grant: %v", err)
		}
	}
	for _, fields := range []string{`"status":"valid"`, grantIDs + `,"status":"valid","auth_start":"bad"`, grantIDs + `,"status":"valid","auth_end":"bad"`,
		grantIDs + `,"status":"valid","auth_start":"2026-01-02 00:00:00","auth_end":"2026-01-01 00:00:00"`, grantIDs + `,"status":"valid","expires_in":1.5`} {
		expect(operationStep{method: grantQueryMethod, biz: `{"app_auth_token":"token"}`, response: `{"code":"10000",` + fields + `}`})
		if _, err := s.QueryGrant(ctx, g.AppAuthToken); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Fatalf("accepted invalid metadata: %v", err)
		}
	}
	other := g
	other.ISVAppID = "00000"
	if _, err := s.Merchant(ctx, other); !errors.Is(err, ErrInvalidGrant) {
		t.Fatal("accepted grant for another ISV")
	}
	g.RefreshExpiresAt = time.Now().Add(-time.Hour)
	if _, err := s.Refresh(ctx, g); !errors.Is(err, ErrInvalidGrant) {
		t.Fatal("sent expired refresh token")
	}
	if _, err := s.Exchange(ctx, ""); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("sent blank code")
	}
	if _, err := s.QueryGrant(ctx, "bad\r\nvalue"); !errors.Is(err, ErrInvalidGrant) {
		t.Fatal("accepted invalid token")
	}
	if _, err := s.client.Query(ctx, "P1"); !errors.Is(err, ErrInvalidGrant) {
		t.Fatal("sent trade without merchant binding")
	}
	expired := *c
	expired.sellerID, expired.authAppID, expired.appAuthToken = "67890", "23456", "token"
	expired.grantEnd = time.Now().Add(-time.Minute)
	if _, err := expired.Query(ctx, "P1"); !errors.Is(err, ErrInvalidGrant) {
		t.Fatal("expired client submitted a trade")
	}
}

func TestISVRedaction(t *testing.T) {
	s, _, provider := newTestISV(t, V3)
	const secret = "opaque+private/credential="
	g := Grant{AppAuthToken: secret, AppRefreshToken: secret}
	bound := *s.client
	bound.appAuthToken = secret
	for _, v := range []any{g, &g, bound, &bound, ISVConfig{PrivateKey: secret}} {
		js, err := json.Marshal(v)
		if err != nil || strings.Contains(string(js)+fmt.Sprintf("%v %+v %#v", v, v, v), secret) {
			t.Fatal("credential leaked into formatting")
		}
	}
	s.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, errors.New(r.URL.String() + " " + secret)
	})
	if _, err := s.QueryGrant(t.Context(), secret); err == nil || strings.Contains(err.Error(), "opaque") || errors.Unwrap(err) != paykoi.ErrInvalidResponse {
		t.Fatal("transport exposed authorization query URL")
	}
	for _, body := range []string{`{"code":"` + secret + `","message":"signed echo"}`,
		`{"code":"ERROR","sub_code":"app_auth_token=` + url.QueryEscape(secret) + `"}`} {
		s.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return v3Response(t, provider, 400, body), nil
		})
		if _, err := s.QueryGrant(t.Context(), secret); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Fatal("provider echoed secret in error")
		}
	}
	s.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return nil, context.DeadlineExceeded
	})
	if _, err := s.QueryGrant(t.Context(), secret); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lost timeout")
	}
}

// Both clients use the same order ID. Account identity and signed tokens must
// stay isolated even when requests overlap on the same ISV transport.
func TestConcurrentMerchants(t *testing.T) {
	s, _, provider := newTestISV(t, "")
	if s.client.protocol != V2 {
		t.Fatal("unexpected default protocol")
	}
	s.client.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		if err := r.ParseForm(); err != nil {
			return nil, err
		}
		method := r.PostForm.Get("method")
		token := r.PostForm.Get("app_auth_token")
		if method == grantQueryMethod {
			if token != "" {
				return nil, errors.New("delegated grant query")
			}
			var query map[string]string
			if err := json.Unmarshal([]byte(r.PostForm.Get("biz_content")), &query); err != nil {
				return nil, err
			}
			token = query["app_auth_token"]
		}
		ids := map[string]string{"merchant-A": grantIDs, "merchant-B": `"auth_app_id":"24680","user_id":"77777"`}[token]
		if ids == "" {
			return nil, errors.New("missing token")
		}
		fields := ids + `,"status":"valid"`
		if method == "alipay.trade.query" {
			fields = strings.Replace(ids, "user_id", "seller_id", 1) + `,"out_trade_no":"P1","trade_no":"T1","trade_status":"TRADE_SUCCESS","total_amount":"1.00"`
		}
		raw := `{"code":"10000",` + fields + `}`
		key := strings.ReplaceAll(method, ".", "_") + "_response"
		body := `{"` + key + `":` + raw + `,"sign":"` + signText(t, provider, raw) + `"}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	var wg sync.WaitGroup
	for _, g := range []Grant{
		{ISVAppID: "12345", AuthAppID: "23456", SellerID: "67890", AppAuthToken: "merchant-A"},
		{ISVAppID: "12345", AuthAppID: "24680", SellerID: "77777", AppAuthToken: "merchant-B"},
	} {
		wg.Go(func() {
			m, err := s.Merchant(t.Context(), g)
			if err != nil {
				t.Error(err)
				return
			}
			for range 5 {
				p, err := m.Lookup(t.Context(), paykoi.PaymentRef{OrderID: "P1"})
				if err != nil || p.Account.AuthorizedAppID != g.AuthAppID || p.Account.MerchantID != g.SellerID || p.State != paykoi.PaymentPaid {
					t.Errorf("wrong payment account: %v", err)
				}
			}
		})
	}
	wg.Wait()
}
