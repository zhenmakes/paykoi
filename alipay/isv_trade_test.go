// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

func TestISVTradeRequests(t *testing.T) {
	base, app, provider := testClient(t)
	auth := regexp.MustCompile(`^ALIPAY-SHA256withRSA (app_id=12345,nonce=[a-f0-9]{32},timestamp=[0-9]{13}),sign=(.+)$`)
	for _, tc := range []struct {
		name     string
		protocol Protocol
		token    string
	}{
		{"V2/direct", V2, ""}, {"V2/ISV", V2, "test-token-A"},
		{"V3/direct", V3, ""}, {"V3/ISV", V3, "test-token-A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := *base
			c.protocol = tc.protocol
			delegated := tc.token != ""
			identity := `"app_id":"12345","seller_id":"67890",`
			wrongApp := "23456"
			if delegated {
				c.authAppID, c.appAuthToken = "23456", tc.token
				identity += `"auth_app_id":"23456",`
				wrongApp = "12345"
			}
			const order = `{"out_trade_no":"A_123"}`
			const paid = tradeFields + `,"trade_status":"TRADE_SUCCESS","total_amount":"10.01"`
			steps := []operationStep{
				{method: "precreate", biz: `{"out_trade_no":"A_123","product_code":"FACE_TO_FACE_PAYMENT","subject":"Tea","total_amount":"10.01"}`, response: identity + `"out_trade_no":"A_123","qr_code":"https://qr.example/1"`},
				{method: "query", biz: order, response: identity + paid},
				{method: "close", biz: `{"out_trade_no":"A_456"}`, response: identity + `"out_trade_no":"A_456","trade_no":"T2"`},
				{method: "refund", biz: `{"out_request_no":"R1","out_trade_no":"A_123","refund_amount":"1.01"}`, response: identity + tradeFields + `,"fund_change":"Y","refund_fee":"1.01"`},
				{method: "fastpay.refund.query", biz: `{"out_request_no":"R1","out_trade_no":"A_123"}`, response: tradeFields + `,"out_request_no":"R1","refund_status":"REFUND_SUCCESS","refund_amount":"1.01"`},
				{method: "query", biz: order, response: `"auth_app_id":"` + wrongApp + `",` + paid},
			}
			c.httpClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				if len(steps) == 0 || r.Method != http.MethodPost {
					t.Fatal("unexpected request")
				}
				s := steps[0]
				steps = steps[1:]
				method := "alipay.trade." + s.method
				headers := r.Header.Values("Alipay-App-Auth-Token")
				if tc.protocol == V2 {
					if r.URL.String() != SandboxGateway || len(headers) != 0 || r.ParseForm() != nil {
						t.Fatal("unexpected form endpoint or token header")
					}
					f := r.PostForm
					text := "app_id=12345&biz_content=" + s.biz + "&charset=utf-8&format=JSON&method=" + method +
						"&sign_type=RSA2&timestamp=" + f.Get("timestamp") + "&version=1.0"
					if delegated {
						text = "app_auth_token=" + tc.token + "&" + text
					}
					if f.Has("app_auth_token") != delegated || len(f["app_auth_token"]) > 1 ||
						f.Get("app_auth_token") != tc.token || f.Get("app_id") != "12345" || f.Get("method") != method ||
						f.Get("biz_content") != s.biz || f.Get("sign") != signText(t, app, text) {
						t.Fatalf("%s: invalid signed V2 form", method)
					}
					body := `{"code":"10000",` + s.response + `}`
					key := strings.ReplaceAll(method, ".", "_") + "_response"
					envelope := `{"` + key + `":` + body + `,"sign":"` + signText(t, provider, body) + `"}`
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(envelope))}, nil
				}
				path := "/v3/" + strings.ReplaceAll(method, ".", "/")
				body, err := io.ReadAll(r.Body)
				match := auth.FindStringSubmatch(r.Header.Get("Authorization"))
				if err != nil || string(body) != s.biz || r.URL.String() != sandboxHost+path || match == nil ||
					(len(headers) != 0) != delegated || len(headers) > 1 || r.Header.Get("Alipay-App-Auth-Token") != tc.token {
					t.Fatalf("%s: invalid V3 request or token placement", method)
				}
				text := match[1] + "\nPOST\n" + path + "\n" + s.biz + "\n"
				if delegated {
					text += tc.token + "\n"
				}
				if match[2] != signText(t, app, text) {
					t.Fatalf("%s: invalid V3 request signature", method)
				}
				return v3Response(t, provider, 200, "{"+s.response+"}"), nil
			})}
			ctx := t.Context()
			req := paykoi.StartRequest{Order: paykoi.CreateRequest{OrderID: "A_123", Subject: "Tea", Amount: paykoi.Amount{Minor: 1001, Currency: paykoi.CNY}}}
			session, err := c.StartQR(ctx, req)
			if err != nil || session.Next != (paykoi.QRCode{Content: "https://qr.example/1"}) ||
				session.Account.MerchantID != "67890" || session.Account.AppID != "12345" || session.Account.AuthorizedAppID != c.authAppID {
				t.Fatalf("QR checkout: %v", err)
			}
			if p, err := c.Lookup(ctx, session.Ref); err != nil || p.State != paykoi.PaymentPaid || p.Account != session.Account {
				t.Fatalf("lookup: %v", err)
			}
			closeReq := paykoi.CloseRequest{Ref: paykoi.PaymentRef{OrderID: "A_456"}}
			if op, err := c.Close(ctx, closeReq); err != nil || op.State != paykoi.OperationSucceeded || op.Account != session.Account {
				t.Fatalf("close: %v", err)
			}
			ref := paykoi.RefundRef{Payment: session.Ref, RequestID: "R1"}
			refundReq := paykoi.RefundRequest{Ref: ref, Amount: paykoi.Amount{Minor: 101, Currency: paykoi.CNY}}
			if op, err := c.Refund(ctx, refundReq); err != nil || op.State != paykoi.OperationSucceeded || op.Account != session.Account {
				t.Fatalf("refund: %v", err)
			}
			if op, err := c.LookupRefund(ctx, ref); err != nil || op.State != paykoi.OperationSucceeded || op.Account != session.Account {
				t.Fatalf("refund lookup without auth_app_id: %v", err)
			}
			if p, err := c.Lookup(ctx, session.Ref); !errors.Is(err, paykoi.ErrInvalidResponse) || p.State != paykoi.PaymentUnknown {
				t.Error("accepted a mismatched auth_app_id")
			}
			if delegated {
				if co, err := c.Create(ctx, req.Order); !errors.Is(err, paykoi.ErrUnsupported) || co.RedirectURL != "" || strings.Contains(err.Error(), tc.token) {
					t.Error("returned an ISV checkout redirect")
				}
				for _, start := range []func(context.Context, paykoi.StartRequest) (paykoi.CheckoutSession, error){c.Start, c.StartWAP, c.StartApp} {
					if s, err := start(ctx, req); !errors.Is(err, paykoi.ErrUnsupported) || s.Next != nil || strings.Contains(err.Error(), tc.token) {
						t.Error("returned an ISV client-side checkout action")
					}
				}
			}
			if len(steps) != 0 {
				t.Fatalf("%d expected requests not sent", len(steps))
			}
		})
	}
}
