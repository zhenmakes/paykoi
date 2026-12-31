// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"errors"
	"net/url"
	"reflect"
	"testing"

	"github.com/zhenmakes/paykoi"
)

func checkRejectedISVEvent(t *testing.T, v paykoi.EventVerifier, form url.Values, want error) {
	t.Helper()
	batch, err := v.VerifyEvents(t.Context(), tradeInput(form))
	if !errors.Is(err, want) || !reflect.DeepEqual(batch, paykoi.EventBatch{}) {
		t.Fatalf("expected empty batch and %v, got %d events and %v", want, len(batch.Events), err)
	}
}

func TestISVTradeNotification(t *testing.T) {
	c, _, provider := testClient(t)
	c.authAppID = "23456"
	form := signedNotice(t, provider, map[string]string{"auth_app_id": "23456"})
	ev := verifyOne(t, c, form)
	change, ok := ev.Data.(paykoi.PaymentChanged)
	if !ok || ev.Account.AppID != "12345" || ev.Account.AuthorizedAppID != "23456" || ev.Account.MerchantID != "67890" ||
		change.Payment.Account != ev.Account || change.Payment.State != paykoi.PaymentPaid {
		t.Fatal("payment must belong to the authorized merchant and ISV app")
	}
	if p, err := c.VerifyNotify(form); err != nil || p.Status != paykoi.StatusPaid {
		t.Fatalf("verified ISV trade rejected by legacy verifier: %v", err)
	}
	refund := verifyOne(t, c, signedNotice(t, provider, map[string]string{
		"auth_app_id": "23456", "out_biz_no": "R1", "refund_fee": "20.00", "gmt_refund": "2026-09-03 14:00:00",
	}))
	r, ok := refund.Data.(paykoi.RefundChanged)
	if !ok || refund.Account != ev.Account || r.Refund.Account != ev.Account {
		t.Fatal("refund lost the authorized merchant")
	}
	for _, fields := range []map[string]string{
		{}, {"auth_app_id": "12345"}, {"auth_app_id": "99999"},
		{"auth_app_id": "23456", "app_id": ""}, {"auth_app_id": "23456", "app_id": "99999"},
		{"auth_app_id": "23456", "seller_id": ""}, {"auth_app_id": "23456", "seller_id": "99999"},
		{"auth_app_id": "23456", "seller_id": "99999", "notify_type": "future_event"},
	} {
		other := signedNotice(t, provider, fields)
		checkRejectedISVEvent(t, c, other, paykoi.ErrInvalidResponse)
		if p, err := c.VerifyNotify(other); !errors.Is(err, paykoi.ErrInvalidResponse) || p != (paykoi.Payment{}) {
			t.Fatalf("legacy verifier accepted an unrelated trade: %v", fields)
		}
	}
	form.Set("auth_app_id", "99999")
	checkRejectedISVEvent(t, c, form, paykoi.ErrInvalidSignature)
}

func TestISVHistoricalNotifications(t *testing.T) {
	s, _, provider := newTestISV(t, V3)
	account := paykoi.AccountRef{Provider: "alipay", Environment: "sandbox", AppID: "12345", MerchantID: "67890", AuthorizedAppID: "23456"}
	v, err := s.Notifications(account)
	if err != nil || v.verifier.appAuthToken != "" || v.verifier.privateKey != nil || v.verifier.httpClient != nil {
		t.Fatalf("expected a local, verification-only account: %v", err)
	}
	form := signedNotice(t, provider, map[string]string{"auth_app_id": "23456"})
	msg := messageForm(t, provider, `{"change_type":"active","subscription":{"subscription_id":"S1"}}`, map[string]string{"auth_app_id": "23456", "seller_id": "67890"})
	for _, tc := range []struct {
		v    paykoi.EventVerifier
		form url.Values
	}{
		{v, form}, {v.Messages(), msg},
	} {
		batch, err := tc.v.VerifyEvents(t.Context(), tradeInput(tc.form))
		if err != nil || len(batch.Events) != 1 || batch.Events[0].Account != account {
			t.Fatalf("verification with historical account: %v", err)
		}
	}
	for _, edit := range []func(*paykoi.AccountRef){
		func(a *paykoi.AccountRef) { a.Provider = "other" },
		func(a *paykoi.AccountRef) { a.Environment = "production" },
		func(a *paykoi.AccountRef) { a.AppID = "00000" },
		func(a *paykoi.AccountRef) { a.MerchantID = "" },
		func(a *paykoi.AccountRef) { a.AuthorizedAppID = "" },
		func(a *paykoi.AccountRef) { a.SubMerchantID = "12345" },
	} {
		bad := account
		edit(&bad)
		if got, err := s.Notifications(bad); got != nil || !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Fatal("accepted an unrelated account")
		}
	}
	account.MerchantID = "77777"
	other, err := s.Notifications(account)
	if err != nil {
		t.Fatal(err)
	}
	checkRejectedISVEvent(t, other, form, paykoi.ErrInvalidResponse)
	checkRejectedISVEvent(t, other.Messages(), msg, paykoi.ErrInvalidResponse)
}

func TestISVSubscriptionNotification(t *testing.T) {
	c, _, provider := testClient(t)
	c.authAppID = "23456"
	const ids = `"app_id":"12345","auth_app_id":"23456","seller_id":"67890"`
	const content = `{` + ids + `,"change_type":"active","subscription":{` + ids + `,"subscription_id":"S1"}}`
	fields := map[string]string{"auth_app_id": "23456", "seller_id": "67890"}
	v := c.Messages()
	for _, body := range []string{content, `{"change_type":"active","subscription":{"subscription_id":"S1"}}`} {
		form := messageForm(t, provider, body, fields)
		batch, err := v.VerifyEvents(t.Context(), tradeInput(form))
		if err != nil || len(batch.Events) != 1 {
			t.Fatalf("expected verified ISV subscription message: %v", err)
		}
		ev := batch.Events[0]
		change, ok := ev.Data.(paykoi.SubscriptionChanged)
		if !ok || change.SubscriptionID != "S1" || ev.Account.AppID != "12345" ||
			ev.Account.AuthorizedAppID != "23456" || ev.Account.MerchantID != "67890" {
			t.Fatal("subscription must belong to the authorized merchant and ISV app")
		}
	}
	// Even matching business data cannot replace missing envelope fields.
	for _, invalid := range []map[string]string{
		nil, {"seller_id": "67890"}, {"auth_app_id": "23456"},
		{"auth_app_id": "12345", "seller_id": "67890"},
		{"auth_app_id": "23456", "seller_id": "99999"},
		{"auth_app_id": "23456", "seller_id": "67890", "app_id": "99999"},
		{"msg_method": "future.message"},
	} {
		checkRejectedISVEvent(t, v, messageForm(t, provider, content, invalid), paykoi.ErrInvalidResponse)
	}
	for _, bad := range []string{
		`{"app_id":"23456"}`, `{"seller_id":"99999"}`, `{"auth_app_id":"12345"}`,
		`{"subscription":{"app_id":"99999"}}`, `{"subscription":{"seller_id":"99999"}}`,
		`{"subscription":{"auth_app_id":"99999"}}`, `{"subscription":"{\"auth_app_id\":\"99999\"}"}`,
	} {
		checkRejectedISVEvent(t, v, messageForm(t, provider, bad, fields), paykoi.ErrInvalidResponse)
	}
	fields["msg_method"] = "future.message"
	checkRejectedISVEvent(t, v, messageForm(t, provider, `{"seller_id":"99999"}`, fields), paykoi.ErrInvalidResponse)
}
