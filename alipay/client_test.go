// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func testConfig(app, provider *rsa.PrivateKey) Config {
	return Config{
		AppID: "12345", SellerID: "67890",
		PrivateKey:      base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(app)),
		AlipayPublicKey: base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PublicKey(&provider.PublicKey)),
	}
}

func testClient(t *testing.T) (*Client, *rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	app, provider := newKey(t), newKey(t)
	c, err := New(testConfig(app, provider))
	if err != nil {
		t.Fatal(err)
	}
	return c, app, provider
}

func signText(t *testing.T, key *rsa.PrivateKey, text string) string {
	t.Helper()
	hash := sha256.Sum256([]byte(text))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(signature)
}

func TestNew(t *testing.T) {
	app, provider := newKey(t), newKey(t)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(app)
	if err != nil {
		t.Fatal(err)
	}
	pkix, err := x509.MarshalPKIXPublicKey(&provider.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		private, public pem.Block
	}{
		{pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(app)}, pem.Block{Type: "RSA PUBLIC KEY", Bytes: x509.MarshalPKCS1PublicKey(&provider.PublicKey)}},
		{pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}, pem.Block{Type: "PUBLIC KEY", Bytes: pkix}},
	}
	for _, tc := range cases {
		cfg := testConfig(app, provider)
		cfg.PrivateKey = string(pem.EncodeToMemory(&tc.private))
		cfg.AlipayPublicKey = string(pem.EncodeToMemory(&tc.public))
		if _, err := New(cfg); err != nil {
			t.Errorf("PEM %s: %v", tc.private.Type, err)
		}
		cfg.PrivateKey = base64.StdEncoding.EncodeToString(tc.private.Bytes)
		cfg.AlipayPublicKey = base64.StdEncoding.EncodeToString(tc.public.Bytes)
		if _, err := New(cfg); err != nil {
			t.Errorf("base64 %s: %v", tc.private.Type, err)
		}
	}
	for _, edit := range []func(*Config){
		func(c *Config) { c.AppID = "invalid" },
		func(c *Config) { c.SellerID = "" },
		func(c *Config) { c.PrivateKey = "secret-invalid-key" },
		func(c *Config) { c.AlipayPublicKey = "secret-invalid-key" },
		func(c *Config) { *c = testConfig(app, app) },
	} {
		cfg := testConfig(app, provider)
		edit(&cfg)
		if _, err := New(cfg); !errors.Is(err, paykoi.ErrInvalidRequest) || strings.Contains(err.Error(), "secret") {
			t.Error("expected a redacted configuration error")
		}
	}
}

// Check the exact outgoing signature without using the SDK's sort or signing helpers.
func checkRequest(t *testing.T, params url.Values, app *rsa.PrivateKey, method, callbackFields string) {
	t.Helper()
	stamp := params.Get("timestamp")
	now, err := time.ParseInLocation(time.DateTime, stamp, time.FixedZone("CN", 8*3600))
	if err != nil || time.Since(now).Abs() > time.Minute {
		t.Error("expected a current timestamp in China Standard Time")
	}
	text := "app_id=12345&biz_content=" + params.Get("biz_content") + "&charset=utf-8&format=JSON&method=" + method +
		callbackFields + "&sign_type=RSA2&timestamp=" + stamp + "&version=1.0"
	if params.Get("method") != method || params.Get("sign") != signText(t, app, text) {
		t.Error("unexpected API method or signature")
	}
}

func TestCreate(t *testing.T) {
	c, app, _ := testClient(t)
	req := paykoi.CreateRequest{
		OrderID: "A_123", Subject: "测试 订单 + 1", Amount: paykoi.Amount{Minor: 1001, Currency: paykoi.CNY},
		NotifyURL: "https://merchant.example/notify", ReturnURL: "https://merchant.example/done?a=1&b=2",
		ExpiresAt: time.Now().UTC().Add(20 * time.Minute),
	}
	co, err := c.Create(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(co.RedirectURL)
	if err != nil || u.Scheme != "https" || u.Host != "openapi-sandbox.dl.alipaydev.com" || u.Path != "/gateway.do" {
		t.Fatal("unexpected redirect target")
	}
	params := u.Query()
	if params.Get("notify_url") != req.NotifyURL || params.Get("return_url") != req.ReturnURL {
		t.Error("callback URL changed")
	}
	checkRequest(t, params, app, "alipay.trade.page.pay", "&notify_url="+req.NotifyURL+"&return_url="+req.ReturnURL)
	var biz map[string]string
	if err := json.Unmarshal([]byte(params.Get("biz_content")), &biz); err != nil {
		t.Fatal(err)
	}
	if biz["out_trade_no"] != req.OrderID || biz["subject"] != req.Subject || biz["total_amount"] != "10.01" ||
		biz["product_code"] != "FAST_INSTANT_TRADE_PAY" || biz["time_expire"] != req.ExpiresAt.Add(8*time.Hour).Format(time.DateTime) {
		t.Error("unexpected checkout fields")
	}
	for _, edit := range []func(*paykoi.CreateRequest){
		func(r *paykoi.CreateRequest) { r.OrderID = "a-1" },
		func(r *paykoi.CreateRequest) { r.Amount.Currency = "USD" },
		func(r *paykoi.CreateRequest) { r.Amount.Minor = 0 },
		func(r *paykoi.CreateRequest) { r.Amount.Minor = maxFen + 1 },
		func(r *paykoi.CreateRequest) { r.Subject = "a&b" },
		func(r *paykoi.CreateRequest) { r.ReturnURL = "javascript:void(0)" },
		func(r *paykoi.CreateRequest) { r.NotifyURL = "/relative" },
		func(r *paykoi.CreateRequest) { r.ExpiresAt = time.Now() },
		func(r *paykoi.CreateRequest) { r.ExpiresAt = time.Now().Add(16 * 24 * time.Hour) },
	} {
		invalid := req
		edit(&invalid)
		if _, err := c.Create(t.Context(), invalid); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("invalid order accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Create(ctx, req); !errors.Is(err, context.Canceled) {
		t.Error("ignored cancellation")
	}
}

func TestVerifyNotify(t *testing.T) {
	c, _, provider := testClient(t)
	makeForm := func(status string) url.Values {
		form := url.Values{
			"app_id": {"12345"}, "seller_id": {"67890"}, "out_trade_no": {"A_123"}, "trade_no": {"900"},
			"trade_status": {status}, "total_amount": {"10.01"}, "sign_type": {"RSA2"},
			"subject": {"测试 订单 + 1"}, "empty": {""},
		}
		signed := "app_id=12345&out_trade_no=A_123&seller_id=67890&subject=测试 订单 + 1&total_amount=10.01&trade_no=900&trade_status=" + status
		form.Set("sign", signText(t, provider, signed))
		return form
	}
	for raw, status := range map[string]paykoi.Status{
		"TRADE_SUCCESS": paykoi.StatusPaid, "TRADE_FINISHED": paykoi.StatusPaid,
		"WAIT_BUYER_PAY": paykoi.StatusPending, "TRADE_CLOSED": paykoi.StatusClosed,
	} {
		form := makeForm(raw)
		want := paykoi.Payment{OrderID: "A_123", TradeID: "900", Status: status, RawStatus: raw, Amount: paykoi.Amount{Minor: 1001, Currency: paykoi.CNY}}
		for range 2 {
			got, err := c.VerifyNotify(form)
			if err != nil || got != want {
				t.Errorf("verify %s: %v", raw, err)
			}
		}
	}
	for key, value := range map[string]string{"total_amount": "99.99", "sign": "bad", "sign_type": "RSA", "subject": "tampered"} {
		form := makeForm("TRADE_SUCCESS")
		form.Set(key, value)
		if _, err := c.VerifyNotify(form); !errors.Is(err, paykoi.ErrInvalidSignature) {
			t.Error("accepted invalid signature")
		}
	}
	form := makeForm("TRADE_SUCCESS")
	other := *c
	other.appID = "999"
	if _, err := other.VerifyNotify(form); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("accepted wrong application")
	}
	other.appID, other.sellerID = "12345", "999"
	if _, err := other.VerifyNotify(form); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("accepted wrong merchant")
	}
	form.Add("total_amount", "10.01")
	if _, err := c.VerifyNotify(form); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("accepted duplicate field")
	}
	if _, err := c.VerifyNotify(makeForm("UNKNOWN")); !errors.Is(err, paykoi.ErrInvalidResponse) {
		t.Error("accepted unknown status")
	}
}

func TestParseFen(t *testing.T) {
	for s, n := range map[string]int64{"0.01": 1, "1": 100, "12.3": 1230, "19.99": 1999, "100000000.00": maxFen} {
		if got, ok := parseFen(s); !ok || got != n {
			t.Errorf("parseFen(%q) = %d, %v", s, got, ok)
		}
	}
	for _, s := range []string{"", "0", "0.000", "0.001", "1.", "1.2.3", "1e3", "NaN", "+1", "-2", " 1", "100000000.01", "9223372036854775807"} {
		if _, ok := parseFen(s); ok {
			t.Errorf("accepted %q", s)
		}
	}
}
