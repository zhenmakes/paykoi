// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

func TestCertificateWire(t *testing.T) {
	cfg, certs, app, provider := testCertificates(t)
	sn := func(data []byte) string {
		t.Helper()
		block, _ := pem.Decode(data)
		if block == nil {
			t.Fatal("expected a PEM certificate")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return certificateSN(cert)
	}
	appSN, alipaySN, rootSN := sn(certs.App), sn(certs.Alipay), sn(certs.Root)
	const request = `{"out_trade_no":"A_123"}`
	const payment = tradeFields + `, "trade_status":"TRADE_SUCCESS","total_amount":"10.01"`
	const path = "/v3/alipay/trade/query"
	auth := regexp.MustCompile(`^ALIPAY-SHA256withRSA (app_id=12345,app_cert_sn=` + appSN + `,nonce=[a-f0-9]{32},timestamp=[0-9]{13}),sign=(.+)$`)

	checkV2 := func(t *testing.T, r *http.Request, token string) {
		t.Helper()
		if r.URL.String() != SandboxGateway || r.ParseForm() != nil || len(r.Header.Values("Alipay-App-Auth-Token")) != 0 {
			t.Fatal("expected a sandbox form POST")
		}
		form := r.PostForm
		text := "alipay_root_cert_sn=" + rootSN
		if token != "" {
			text += "&app_auth_token=" + token
		}
		text += "&app_cert_sn=" + appSN + "&app_id=12345&biz_content=" + request +
			"&charset=utf-8&format=JSON&method=alipay.trade.query&sign_type=RSA2&timestamp=" + form.Get("timestamp") + "&version=1.0"
		if form.Get("app_id") != cfg.AppID || form.Get("method") != "alipay.trade.query" ||
			form.Get("biz_content") != request || form.Get("app_cert_sn") != appSN || form.Get("alipay_root_cert_sn") != rootSN ||
			len(form["app_auth_token"]) > 1 || form.Has("app_auth_token") != (token != "") || form.Get("app_auth_token") != token ||
			form.Get("sign") != signText(t, app, text) {
			t.Fatal("invalid V2 certificate fields or signature")
		}
	}
	checkV3 := func(t *testing.T, r *http.Request, token string) {
		t.Helper()
		body, err := io.ReadAll(r.Body)
		fields := auth.FindStringSubmatch(r.Header.Get("Authorization"))
		if err != nil || string(body) != request || r.URL.String() != sandboxHost+path || fields == nil ||
			len(r.Header.Values("Alipay-Root-Cert-Sn")) != 1 || r.Header.Get("Alipay-Root-Cert-Sn") != rootSN ||
			(len(r.Header.Values("Alipay-App-Auth-Token")) != 0) != (token != "") ||
			r.Header.Get("Alipay-App-Auth-Token") != token {
			t.Fatal("invalid V3 certificate request")
		}
		// The root SN header is outside the signature. The app SN is inside.
		text := fields[1] + "\nPOST\n" + path + "\n" + request + "\n"
		if token != "" {
			text += token + "\n"
		}
		if fields[2] != signText(t, app, text) {
			t.Fatal("invalid V3 certificate signature")
		}
	}

	for _, tc := range []struct {
		name  string
		proto Protocol
		token string
	}{
		{"V2/direct", V2, ""}, {"V2/ISV", V2, "test-token-A"},
		{"V3/direct", V3, ""}, {"V3/ISV", V3, "test-token-A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewWithOptions(cfg, Options{Protocol: tc.proto, Certificates: &certs})
			if err != nil {
				t.Fatal(err)
			}
			if tc.token != "" {
				c.authAppID, c.appAuthToken = "23456", tc.token
			}
			for _, reply := range []struct {
				name            string
				sns             []string
				wrongKey, valid bool
			}{
				{"trusted", []string{alipaySN}, false, true},
				{"absent", nil, false, tc.proto == V3},
				{"empty", []string{""}, false, false},
				{"unknown", []string{appSN}, false, false},
				{"duplicate", []string{alipaySN, alipaySN}, false, false},
				{"wrong key", []string{alipaySN}, true, false},
				{"absent and wrong key", nil, true, false},
			} {
				t.Run(reply.name, func(t *testing.T) {
					key := provider
					if reply.wrongKey {
						key = app
					}
					calls := 0
					c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						calls++
						if calls != 1 || r.Method != http.MethodPost {
							t.Fatal("unexpected outbound request")
						}
						if tc.proto == V2 {
							checkV2(t, r, tc.token)
							// Only the original response object is signed. The SN is its sibling.
							raw := `{ "code":"10000",` + payment + ` }`
							body := `{"alipay_trade_query_response":` + raw + `,"sign":"` + signText(t, key, raw) + `"`
							for _, value := range reply.sns {
								body += `,"alipay_cert_sn":"` + value + `"`
							}
							return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body + "}"))}, nil
						}
						checkV3(t, r, tc.token)
						res := v3Response(t, key, 200, "{ "+payment+" }")
						for _, value := range reply.sns {
							res.Header.Add("Alipay-Sn", value)
						}
						return res, nil
					})
					p, err := c.Lookup(t.Context(), paykoi.PaymentRef{OrderID: "A_123"})
					if calls != 1 {
						t.Fatal("expected one intercepted query")
					}
					if reply.valid {
						if err != nil || p.State != paykoi.PaymentPaid || p.Ref.TradeID != operationTrade || p.Account != c.account() {
							t.Fatalf("expected authenticated payment: %v", err)
						}
					} else if p.State != paykoi.PaymentUnknown || p.Captured != nil ||
						(!errors.Is(err, paykoi.ErrInvalidSignature) && !errors.Is(err, paykoi.ErrInvalidResponse)) {
						t.Fatalf("expected untrusted response to be rejected: %v", err)
					}
				})
			}
		})
	}
}
