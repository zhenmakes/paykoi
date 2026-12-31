// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func messageForm(t *testing.T, provider *rsa.PrivateKey, content string, fields map[string]string) url.Values {
	t.Helper()
	form := url.Values{
		"app_id": {"12345"}, "notify_id": {"M1"}, "utc_timestamp": {"1786345479770"},
		"msg_method": {"alipay.trade.subscription.changed"}, "version": {"1.1"},
		"charset": {"UTF-8"}, "sign_type": {"RSA2"}, "biz_content": {content},
	}
	for key, value := range fields {
		form.Set(key, value)
	}
	form.Set("sign", signText(t, provider, string(canonical(form, true))))
	return form
}

func TestMessagesSubscription(t *testing.T) {
	c, _, provider := testClient(t)
	const sub = `{"subscription_id":"S1","subscription_status":"ACTIVE","cancel_at_period_end":true,"current_period_end":"2026-09-30 13:00:00"}`
	quoted, _ := json.Marshal(sub)
	for _, raw := range []string{sub, string(quoted)} {
		content := `{ "change_type":"cancel_at_period_end", "change_date":"2026-08-10 14:00:00",
			"out_trade_no":"P1", "trade_no":"T1", "order_no":"other", "pay_channel":"ALIPAY",
			"pay_amount":"1001", "out_req_no":"中文 + %25", "subscription":` + raw + ` }`
		form := messageForm(t, provider, content, nil)
		// Check the original decoded value, including its whitespace, independently.
		text := "app_id=12345&biz_content=" + content + "&charset=UTF-8&msg_method=alipay.trade.subscription.changed" +
			"&notify_id=M1&utc_timestamp=1786345479770&version=1.1"
		form.Set("sign", signText(t, provider, text))
		in := tradeInput(form)
		batch, err := c.Messages().VerifyEvents(t.Context(), in)
		if err != nil || len(batch.Events) != 1 || batch.Ack.StatusCode != 200 || string(batch.Ack.Body) != "success" {
			t.Fatalf("expected a verified subscription message, got %v", err)
		}
		event := batch.Events[0]
		if event.Source != "app_gateway" || event.Account != c.account() || event.RawType != "alipay.trade.subscription.changed" ||
			event.EventID != "M1" || event.DeliveryID != "" || event.Version != "1.1" ||
			event.SentAt == nil || event.SentAt.UnixMilli() != 1786345479770 || event.SentAt.Location() != time.UTC ||
			event.OccurredAt == nil || event.OccurredAt.Format(time.RFC3339) != "2026-08-10T06:00:00Z" ||
			event.ReceivedAt != in.ReceivedAt.UTC() {
			t.Error("unexpected subscription envelope")
		}
		change, ok := event.Data.(paykoi.SubscriptionChanged)
		if !ok || change.Kind() != paykoi.EventSubscriptionChanged || change.SubscriptionID != "S1" ||
			change.Change != "cancel_at_period_end" || change.State != "ACTIVE" ||
			change.CancelAtPeriodEnd == nil || !*change.CancelAtPeriodEnd || change.PeriodEnd == nil ||
			change.PeriodEnd.Format(time.RFC3339) != "2026-09-30T05:00:00Z" ||
			change.RelatedPayment == nil || *change.RelatedPayment != (paykoi.PaymentRef{OrderID: "P1", TradeID: "T1"}) {
			t.Error("unexpected subscription details")
		}
	}
	for _, action := range []string{"active", "period_extend", "item_update", "item_downgrade", "item_cancel_revert", "trialing", "cancel"} {
		content := `{"change_type":"` + action + `","order_no":"other","pay_channel":"ALIPAY","subscription":{"subscription_id":"S2","cancel_at_period_end":false}}`
		form := messageForm(t, provider, content, map[string]string{"seller_id": "67890"})
		batch, err := c.Messages().VerifyEvents(t.Context(), tradeInput(form))
		if err != nil || len(batch.Events) != 1 {
			t.Fatalf("%s: %v", action, err)
		}
		change, ok := batch.Events[0].Data.(paykoi.SubscriptionChanged)
		if !ok || change.Change != action || change.CancelAtPeriodEnd == nil || *change.CancelAtPeriodEnd ||
			change.RelatedPayment != nil || change.PeriodEnd != nil || batch.Events[0].OccurredAt != nil {
			t.Errorf("%s: unexpected optional fields", action)
		}
	}
}

func TestMessagesUnresolved(t *testing.T) {
	c, _, provider := testClient(t)
	for _, tc := range []struct {
		content, reason string
		fields          map[string]string
	}{
		{"opaque", "unknown_type", map[string]string{"msg_method": "other.message"}},
		{"opaque", "unknown_version", map[string]string{"version": "1.0"}},
		{`{"change_type":"active","trade_no":"T1"}`, "missing_reference", nil},
		{`{"change_type":"cancel","subscription":{}}`, "missing_reference", nil},
		{`{"change_type":"future","subscription":{"subscription_id":"S1"}}`, "unknown_change", nil},
	} {
		form := messageForm(t, provider, tc.content, tc.fields)
		batch, err := c.Messages().VerifyEvents(t.Context(), tradeInput(form))
		if err != nil || len(batch.Events) != 1 {
			t.Fatalf("%s: %v", tc.reason, err)
		}
		ev := batch.Events[0]
		u, ok := ev.Data.(paykoi.Unresolved)
		if !ok || u.Reason != tc.reason || ev.RawType != form.Get("msg_method") || ev.Version != form.Get("version") {
			t.Errorf("%s: unexpected event", tc.reason)
		}
	}
}

func TestMessagesIsolationAndVerification(t *testing.T) {
	c, _, provider := testClient(t)
	const content = `{"change_type":"active","subscription":{"subscription_id":"S1"}}`
	check := func(v paykoi.EventVerifier, form url.Values, want error) {
		t.Helper()
		batch, err := v.VerifyEvents(t.Context(), tradeInput(form))
		if !errors.Is(err, want) || !reflect.DeepEqual(batch, paykoi.EventBatch{}) || strings.Contains(err.Error(), "private") {
			t.Fatalf("expected empty batch and redacted %v, got %v", want, err)
		}
	}
	v := c.Messages()
	check(v, signedNotice(t, provider, nil), paykoi.ErrInvalidResponse)
	check(c, messageForm(t, provider, content, map[string]string{"seller_id": "67890"}), paykoi.ErrInvalidResponse)
	for _, fields := range []map[string]string{
		{"app_id": "999"}, {"seller_id": "999"}, {"seller_id": ""}, {"charset": "GBK"},
		{"notify_id": ""}, {"msg_method": ""}, {"version": ""}, {"utc_timestamp": "1786345479"},
		{"utc_timestamp": "private-value"}, {"trade_status": "TRADE_SUCCESS"}, {"notify_type": "trade_status_sync"},
	} {
		check(v, messageForm(t, provider, content, fields), paykoi.ErrInvalidResponse)
	}
	for _, bad := range []string{
		"private", `{"seller_id":"999"}`, `{"change_type":"active","CHANGE_TYPE":"cancel"}`,
		`{"subscription":{"app_id":"999"}}`, `{"subscription":{"subscription_id":"S1","subscription_id":"S2"}}`,
		`{"subscription":"private"}`, `{"change_date":"private"}`, `{"change_type":"cancel","subscription":{"subscription_id":"S1","current_period_end":"private"}}`,
	} {
		check(v, messageForm(t, provider, bad, nil), paykoi.ErrInvalidResponse)
	}
	form := messageForm(t, provider, content, nil)
	form.Set("biz_content", "private")
	check(v, form, paykoi.ErrInvalidSignature)
	form.Add("biz_content", content)
	check(v, form, paykoi.ErrInvalidResponse)
}
