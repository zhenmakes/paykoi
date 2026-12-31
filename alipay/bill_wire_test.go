// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

func TestBillWire(t *testing.T) {
	base, app, provider := testClient(t)
	const method = "alipay.data.dataservice.bill.downloadurl.query"
	const path = "/v3/alipay/data/dataservice/bill/downloadurl/query?bill_date=2025-01-02&bill_type=trade&secure=true"
	const delegate = "private-merchant-token"
	// Re-encoding the query would change the escaping and reorder the fields.
	const link = "https://dwbillcenter.alipay.com/downloadBillFile.resource?token=private-bill%2B%2f%3D&file=01"
	const trade = "支付宝交易号,商户订单号,业务类型,订单金额（元）,完成时间\r\n" +
		"2025010222000100000000000001,A_123,交易,10.01,2025-01-02 13:45:00\r\n"
	const fund = "账务流水号,业务类型,收入（元）,支出（元）,发生时间\r\n" +
		"2025010222000100000000000002,交易,10.01,0.00,2025-01-02 13:45:00\r\n"
	auth := regexp.MustCompile(`^ALIPAY-SHA256withRSA (app_id=12345,nonce=[a-f0-9]{32},timestamp=[0-9]{13}),sign=(.+)$`)

	for _, tc := range []struct {
		name    string
		proto   Protocol
		request BillRequest
		kind    paykoi.StatementType
		csv     string
	}{
		{"V2_direct", V2, BillRequest{Type: FundBill, Date: "2025-01"}, paykoi.FundStatement, fund},
		{"V3_ISV", V3, BillRequest{Type: TradeBill, Date: "2025-01-02"}, paykoi.TradeStatement, trade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := *base
			c.protocol = tc.proto
			jar, err := cookiejar.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			host, err := url.Parse(link)
			if err != nil {
				t.Fatal(err)
			}
			jar.SetCookies(host, []*http.Cookie{{Name: "session", Value: "private-cookie"}})
			c.httpClient.Jar = jar
			if tc.proto == V3 {
				c.authAppID, c.appAuthToken = "23456", delegate
			}
			gateway := func(t *testing.T, r *http.Request, target string, badSignature bool) *http.Response {
				t.Helper()
				key := provider
				if badSignature {
					key = app
				}
				encoded, err := json.Marshal(target)
				if err != nil {
					t.Fatal(err)
				}
				fields := `"bill_download_url":` + string(encoded)
				if tc.proto == V2 {
					const biz = `{"bill_date":"2025-01","bill_type":"signcustomer","secure":"true"}`
					if r.Method != http.MethodPost || r.URL.String() != SandboxGateway || r.ParseForm() != nil ||
						r.PostForm.Get("biz_content") != biz || r.PostForm.Has("app_auth_token") {
						t.Fatal("expected a direct V2 form requesting an HTTPS bill")
					}
					checkRequest(t, r.PostForm, app, method, "")
					raw := `{ "code":"10000",` + fields + ` }`
					body := `{"alipay_data_dataservice_bill_downloadurl_query_response":` + raw + `,"sign":"` + signText(t, key, raw) + `"}`
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
				}
				match := auth.FindStringSubmatch(r.Header.Get("Authorization"))
				if r.Method != http.MethodGet || r.URL.String() != sandboxHost+path || r.ContentLength != 0 ||
					(r.Body != nil && r.Body != http.NoBody) || r.Header.Get("Alipay-App-Auth-Token") != delegate ||
					match == nil || match[2] != signText(t, app, match[1]+"\nGET\n"+path+"\n\n"+delegate+"\n") {
					t.Fatal("invalid V3 bill query, token or signature")
				}
				return v3Response(t, key, http.StatusOK, "{ "+fields+" }")
			}
			for _, test := range []struct {
				name, target string
				status       int // Zero means no download should be attempted.
				badSignature bool
			}{
				{"success", link, http.StatusOK, false},
				{"invalid signature", link, 0, true},
				{"missing URL", "", 0, false},
				{"insecure", strings.Replace(link, "https:", "http:", 1), 0, false},
				{"foreign host", strings.Replace(link, "alipay.com", "alipay.com.example", 1), 0, false},
				{"user info", strings.Replace(link, "//", "//private-user@", 1), 0, false},
				{"custom port", strings.Replace(link, ".com/", ".com:8443/", 1), 0, false},
				{"other path", strings.Replace(link, "downloadBillFile.resource", "other", 1), 0, false},
				{"fragment", link + "#private-fragment", 0, false},
				{"other merchant", link + "&userId=11111", 0, false},
				{"duplicate merchant", link + "&pid=67890&pid=67890", 0, false},
				{"redirect", link, http.StatusTemporaryRedirect, false},
				{"expired", link, http.StatusForbidden, false},
				{"transport error", link, -1, false},
			} {
				t.Run(test.name, func(t *testing.T) {
					calls := 0
					c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
						if r.Body != nil {
							defer r.Body.Close()
						}
						calls++
						if calls == 1 {
							return gateway(t, r, test.target, test.badSignature), nil
						}
						if calls != 2 || test.status == 0 {
							t.Fatal("unexpected download, redirect or retry")
						}
						if r.Method != http.MethodGet || r.URL.String() != link || r.ContentLength != 0 {
							t.Fatal("download URL or request changed")
						}
						for name := range r.Header {
							switch strings.ToLower(name) {
							case "authorization", "proxy-authorization", "cookie", "referer":
								t.Fatalf("forwarded %s to bill host", name)
							}
							if strings.HasPrefix(strings.ToLower(name), "alipay-") {
								t.Fatal("forwarded gateway headers to bill host")
							}
						}
						if test.status < 0 {
							return nil, errors.New("private-download-error")
						}
						res := &http.Response{StatusCode: test.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.csv))}
						if test.status == http.StatusTemporaryRedirect {
							res.Header.Set("Location", "https://other.example/private-redirect")
						}
						return res, nil
					})
					got, err := c.DownloadBill(t.Context(), tc.request)
					wantCalls := 1
					if test.status != 0 {
						wantCalls++
					}
					if calls != wantCalls {
						t.Fatalf("expected %d intercepted requests, got %d", wantCalls, calls)
					}
					if test.status == http.StatusOK {
						if err != nil || got.Account != c.account() || got.Type != tc.kind || got.Period != tc.request.Date || len(got.Lines) != 1 {
							t.Fatalf("expected one statement line on the bound account, got %d, %v", len(got.Lines), err)
						}
						return
					}
					if err == nil || len(got.Lines) != 0 || (test.badSignature && !errors.Is(err, paykoi.ErrInvalidSignature)) {
						t.Fatal("expected rejection without statement lines")
					}
					var urlErr *url.Error
					if strings.Contains(err.Error(), "private-") || strings.Contains(err.Error(), "downloadBillFile") || errors.As(err, &urlErr) {
						t.Fatal("error exposed a download URL or credential")
					}
				})
			}
		})
	}
}
