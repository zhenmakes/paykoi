// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func TestBarcodeCertificateISVWire(t *testing.T) {
	cfg, certs, app, provider := testCertificates(t)
	const code, token = "281234567890123456", "test-merchant-token"
	const path = "/v3/alipay/trade/pay"
	req := paykoi.BarcodeRequest{
		Order:    paykoi.CreateRequest{OrderID: "A_123", Subject: "茶 + 1", Amount: paykoi.Amount{Currency: paykoi.CNY, Minor: 1001}},
		AuthCode: code, StoreID: "S1", TerminalID: "T2", OperatorID: "P3",
	}
	const biz = `{"auth_code":"` + code + `","operator_id":"P3","out_trade_no":"A_123","product_code":"FACE_TO_FACE_PAYMENT",` +
		`"scene":"bar_code","store_id":"S1","subject":"茶 + 1","terminal_id":"T2","total_amount":"10.01"}`
	const fields = tradeFields + `,"total_amount":"10.01","gmt_payment":"2026-07-09 10:15:20","app_id":"12345",`
	const merchant = `"seller_id":"67890","auth_app_id":"23456"`
	for _, proto := range []Protocol{V2, V3} {
		t.Run(string(proto), func(t *testing.T) {
			c, err := NewWithOptions(cfg, Options{Protocol: proto, Certificates: &certs})
			if err != nil {
				t.Fatal(err)
			}
			c.authAppID, c.appAuthToken = "23456", token
			set := c.certs.current.Load()
			var providerSN string
			for sn := range set.alipay {
				providerSN = sn
			}
			auth := regexp.MustCompile(`^ALIPAY-SHA256withRSA (app_id=12345,app_cert_sn=` + set.appSN + `,nonce=[a-f0-9]{32},timestamp=[0-9]{13}),sign=(.+)$`)
			check := func(t *testing.T, r *http.Request) {
				t.Helper()
				if r.Method != http.MethodPost || strings.Contains(fmt.Sprint(r.Header), code) {
					t.Fatal("expected a server-side POST without the payment code in headers")
				}
				if proto == V2 {
					if r.URL.String() != SandboxGateway || r.ParseForm() != nil || len(r.Header.Values("Alipay-App-Auth-Token")) != 0 {
						t.Fatal("invalid V2 endpoint or form")
					}
					f := r.PostForm
					for k, v := range f {
						if len(v) != 1 || strings.Contains(k, code) || (k != "biz_content" && strings.Contains(v[0], code)) {
							t.Fatal("ambiguous form or payment code outside biz_content")
						}
					}
					text := "alipay_root_cert_sn=" + set.rootSN + "&app_auth_token=" + token + "&app_cert_sn=" + set.appSN +
						"&app_id=12345&biz_content=" + biz + "&charset=utf-8&format=JSON&method=alipay.trade.pay" +
						"&sign_type=RSA2&timestamp=" + f.Get("timestamp") + "&version=1.0"
					if f.Get("method") != "alipay.trade.pay" || f.Get("app_id") != cfg.AppID || f.Get("biz_content") != biz || f.Get("app_auth_token") != token ||
						f.Get("app_cert_sn") != set.appSN || f.Get("alipay_root_cert_sn") != set.rootSN || f.Get("sign") != signText(t, app, text) {
						t.Fatal("unexpected V2 barcode request or signature")
					}
					return
				}
				body, err := io.ReadAll(r.Body)
				m := auth.FindStringSubmatch(r.Header.Get("Authorization"))
				if err != nil || string(body) != biz || r.URL.String() != sandboxHost+path ||
					len(r.Header.Values("Alipay-App-Auth-Token")) != 1 || r.Header.Get("Alipay-App-Auth-Token") != token ||
					len(r.Header.Values("Alipay-Root-Cert-Sn")) != 1 || r.Header.Get("Alipay-Root-Cert-Sn") != set.rootSN ||
					m == nil || m[2] != signText(t, app, m[1]+"\nPOST\n"+path+"\n"+biz+"\n"+token+"\n") {
					t.Fatal("unexpected V3 barcode request or signature")
				}
			}
			for _, tc := range []struct {
				name, identity string
				want           error
			}{
				{"success", merchant, nil},
				{"wrong signature", merchant, paykoi.ErrInvalidSignature},
				{"wrong seller", `"seller_id":"99999","auth_app_id":"23456"`, paykoi.ErrInvalidResponse},
				{"wrong app", `"seller_id":"67890","auth_app_id":"12345"`, paykoi.ErrInvalidResponse},
			} {
				t.Run(tc.name, func(t *testing.T) {
					calls := 0
					c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						defer r.Body.Close()
						calls++
						if calls > 1 {
							t.Fatal("resubmitted a payment code")
						}
						check(t, r)
						key := provider
						if tc.want == paykoi.ErrInvalidSignature {
							key = app
						}
						if proto == V2 {
							raw := `{ "code":"10000",` + fields + tc.identity + ` }`
							body := `{"alipay_trade_pay_response":` + raw + `,"alipay_cert_sn":"` + providerSN + `","sign":"` + signText(t, key, raw) + `"}`
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
						}
						res := v3Response(t, key, http.StatusOK, "{ "+fields+tc.identity+" }")
						res.Header.Set("Alipay-Sn", providerSN)
						return res, nil
					})
					got, err := c.PayBarcode(t.Context(), req)
					if text := fmt.Sprint(got, err); strings.Contains(text, code) || strings.Contains(text, token) {
						t.Fatal("credentials leaked in the result")
					}
					if calls != 1 || !errors.Is(err, tc.want) {
						t.Fatalf("got %d requests and error %v, want one request and error %v", calls, err, tc.want)
					}
					if err != nil {
						if got.State != paykoi.PaymentUnknown || got.Captured != nil {
							t.Fatal("untrusted response created a payment")
						}
						return
					}
					if got.Account != c.account() || got.Ref != (paykoi.PaymentRef{OrderID: "A_123", TradeID: operationTrade}) ||
						got.State != paykoi.PaymentPaid || got.Amount != req.Order.Amount || got.Captured == nil || *got.Captured != req.Order.Amount ||
						got.PaidAt == nil || got.PaidAt.Format(time.RFC3339) != "2026-07-09T02:15:20Z" {
						t.Fatal("unexpected payment snapshot")
					}
				})
			}
		})
	}
}
