// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func TestStartQR(t *testing.T) {
	c, app, provider := testClient(t)
	const notice = "https://merchant.example/notify"
	req := paykoi.StartRequest{Order: paykoi.CreateRequest{OrderID: "A_1", Subject: "Tea", Amount: paykoi.Amount{Minor: 888, Currency: paykoi.CNY}, NotifyURL: notice}}
	const success = `{"code":"10000","out_trade_no":"A_1","qr_code":"https://qr.example/pay?q=123"}`
	reply := success
	posts := 0
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		defer r.Body.Close()
		posts++
		if r.URL.String() != SandboxGateway || r.Method != http.MethodPost || r.ParseForm() != nil ||
			r.PostForm.Get("notify_url") != notice ||
			r.PostForm.Get("biz_content") != `{"out_trade_no":"A_1","product_code":"FACE_TO_FACE_PAYMENT","subject":"Tea","total_amount":"8.88"}` {
			t.Fatal("invalid V2 precreate request")
		}
		checkRequest(t, r.PostForm, app, "alipay.trade.precreate", "&notify_url="+notice)
		signed := `{"alipay_trade_precreate_response":` + reply + `,"sign":"` + signText(t, provider, reply) + `"}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(signed))}, nil
	})
	before := time.Now().UTC().Truncate(time.Second)
	got, err := c.StartQR(t.Context(), req)
	if got.ExpiresAt == nil || got.ExpiresAt.Before(before.Add(2*time.Hour)) || got.ExpiresAt.After(time.Now().Add(2*time.Hour)) {
		t.Fatal("missing QR expiry bound")
	}
	if err != nil || got.Account != c.account() || got.Ref.OrderID != "A_1" || got.Next != (paykoi.QRCode{Content: "https://qr.example/pay?q=123"}) {
		t.Fatalf("unexpected QR response: %+v, %v", got, err)
	}
	for _, bad := range []string{strings.Replace(success, "A_1", "A_2", 1), `{"code":"10000","out_trade_no":"A_1"}`} {
		reply = bad
		got, err = c.StartQR(t.Context(), req)
		if !errors.Is(err, paykoi.ErrInvalidResponse) || got.Next != nil {
			t.Fatal("accepted invalid QR response")
		}
	}
	req.Order.ReturnURL = "https://merchant.example/done"
	if _, err = c.StartQR(t.Context(), req); !errors.Is(err, paykoi.ErrUnsupported) || posts != 3 {
		t.Fatal("ignored redirect parameter")
	}
}
