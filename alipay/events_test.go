// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func signedNotice(t *testing.T, provider *rsa.PrivateKey, fields map[string]string) url.Values {
	t.Helper()
	form := url.Values{
		"app_id": {"12345"}, "seller_id": {"67890"}, "out_trade_no": {"P1"}, "trade_no": {"T1"},
		"total_amount": {"100.00"}, "trade_status": {"TRADE_SUCCESS"}, "notify_type": {"trade_status_sync"},
		"notify_id": {"N1"}, "notify_time": {"2026-09-03 13:45:12"}, "sign_type": {"RSA2"},
		"subject": {"甲 + %25"}, "buyer_logon_id": {"private@example.org"},
	}
	for name, value := range fields {
		if value == "" {
			form.Del(name)
		} else {
			form.Set(name, value)
		}
	}
	form.Set("sign", signText(t, provider, string(canonical(form, true))))
	return form
}

func tradeInput(form url.Values) paykoi.WebhookInput {
	return paykoi.WebhookInput{
		Method: http.MethodPost, RequestURI: "/notify?total_amount=0.01&out_biz_no=ignored",
		Header: http.Header{"Content-Type": {"application/x-www-form-urlencoded; charset=UTF-8"}},
		Body:   []byte(form.Encode()), ReceivedAt: time.Date(2026, 9, 3, 13, 45, 14, 0, chinaTime),
	}
}

func verifyOne(t *testing.T, c *Client, form url.Values) paykoi.Event {
	t.Helper()
	batch, err := c.VerifyEvents(t.Context(), tradeInput(form))
	if err != nil || len(batch.Events) != 1 || batch.Events[0].Data == nil {
		t.Fatalf("expected one authenticated event, got %d, %v", len(batch.Events), err)
	}
	if batch.Ack.StatusCode != http.StatusOK || !strings.HasPrefix(batch.Ack.ContentType, "text/plain") ||
		string(batch.Ack.Body) != "success" {
		t.Error("unexpected success acknowledgement")
	}
	return batch.Events[0]
}

func TestVerifyEventsPayment(t *testing.T) {
	c, app, provider := testClient(t)
	form := signedNotice(t, provider, map[string]string{
		"version": "1.0", "auth_app_id": "12345", "gmt_payment": "2026-09-03 13:41:00",
		"buyer_pay_amount": "88", "receipt_amount": "90",
	})
	event := verifyOne(t, c, form)
	if !reflect.DeepEqual(event, verifyOne(t, c, form)) {
		t.Fatal("redelivery changed the event")
	}
	v3, err := NewWithProtocol(testConfig(app, provider), V3)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(event, verifyOne(t, v3, form)) {
		t.Fatal("server API protocol changed the notification")
	}
	if event.Source != "trade_notify" || event.EventID != "N1" || event.DeliveryID != "" ||
		event.RawType != "trade_status_sync" || event.Version != "1.0" || event.Account != c.account() ||
		event.SentAt == nil || event.SentAt.Format(time.RFC3339) != "2026-09-03T05:45:12Z" ||
		event.ReceivedAt.Format(time.RFC3339) != "2026-09-03T05:45:14Z" {
		t.Error("unexpected notification metadata")
	}
	change, ok := event.Data.(paykoi.PaymentChanged)
	p := change.Payment
	if !ok || change.Kind() != paykoi.EventPaymentChanged || p.Account != event.Account || p.State != paykoi.PaymentPaid ||
		p.Ref != (paykoi.PaymentRef{OrderID: "P1", TradeID: "T1"}) || p.RawStatus != "TRADE_SUCCESS" ||
		p.Amount != (paykoi.Amount{Minor: 10000, Currency: paykoi.CNY}) || p.Refunded != nil ||
		p.PaidAt == nil || p.PaidAt.Format(time.RFC3339) != "2026-09-03T05:41:00Z" ||
		event.OccurredAt == nil || !p.PaidAt.Equal(*event.OccurredAt) {
		t.Fatalf("unexpected payment observation %#v", p)
	}
	for _, tc := range []struct {
		status string
		state  paykoi.PaymentState
	}{
		{"WAIT_BUYER_PAY", paykoi.PaymentPending}, {"TRADE_SUCCESS", paykoi.PaymentPaid},
		{"TRADE_FINISHED", paykoi.PaymentPaid},
	} {
		ev := verifyOne(t, c, signedNotice(t, provider, map[string]string{"trade_status": tc.status}))
		got, ok := ev.Data.(paykoi.PaymentChanged)
		if !ok || got.Payment.RawStatus != tc.status || got.Payment.State != tc.state ||
			got.Payment.PaidAt != nil || ev.OccurredAt != nil || ev.Version != "" {
			t.Errorf("%s: unexpected payment or fabricated optional fields", tc.status)
		}
	}
	ev := verifyOne(t, c, signedNotice(t, provider, map[string]string{
		"trade_status": "TRADE_CLOSED", "gmt_close": "2026-09-03 13:42:00", "refund_fee": "0.00",
	}))
	got, ok := ev.Data.(paykoi.PaymentChanged)
	if !ok || got.Payment.State != paykoi.PaymentClosed || got.Payment.Refunded == nil ||
		got.Payment.Refunded.Minor != 0 || ev.OccurredAt == nil || ev.OccurredAt.Format(time.RFC3339) != "2026-09-03T05:42:00Z" {
		t.Error("failed to recognize an unpaid timeout")
	}
}

func TestVerifyEventsRefund(t *testing.T) {
	c, _, provider := testClient(t)
	// R1 is redelivered after R2. Neither total is a per-request amount.
	for _, tc := range []struct {
		status, id, total string
		fen               int64
	}{
		{"TRADE_SUCCESS", "R2", "50", 5000},
		{"TRADE_SUCCESS", "R1", "30.00", 3000},
		{"TRADE_CLOSED", "R3", "100", 10000},
	} {
		form := signedNotice(t, provider, map[string]string{
			"notify_id": "notice-" + tc.id, "trade_status": tc.status, "out_biz_no": tc.id,
			"gmt_refund": "2026-09-03 13:43:00.320", "refund_fee": tc.total, "send_back_fee": "18.00",
			"gmt_payment": "2026-09-03 13:41:00",
		})
		event := verifyOne(t, c, form)
		change, ok := event.Data.(paykoi.RefundChanged)
		r := change.Refund
		if !ok || change.Kind() != paykoi.EventRefundChanged || r.Account != event.Account ||
			r.State != paykoi.OperationSucceeded || r.Amount != nil || r.RefundedTotal == nil ||
			*r.RefundedTotal != (paykoi.Amount{Minor: tc.fen, Currency: paykoi.CNY}) ||
			r.Ref != (paykoi.RefundRef{Payment: paykoi.PaymentRef{OrderID: "P1", TradeID: "T1"}, RequestID: tc.id}) ||
			r.SucceededAt == nil || r.SucceededAt.Format(time.RFC3339Nano) != "2026-09-03T05:43:00.32Z" ||
			event.OccurredAt == nil || !event.OccurredAt.Equal(*r.SucceededAt) {
			t.Errorf("%s: unexpected refund %#v", tc.id, r)
		}
		if p, err := c.VerifyNotify(form); !errors.Is(err, paykoi.ErrInvalidResponse) || p != (paykoi.Payment{}) {
			t.Errorf("%s: legacy verifier accepted a refund", tc.id)
		}
	}
}

func TestVerifyEventsUnresolved(t *testing.T) {
	c, _, provider := testClient(t)
	for _, fields := range []map[string]string{
		{"out_biz_no": "split1"},
		{"additional_status": "SELLER_NOT_RECEIVED"},
		{"gmt_refund": "2026-09-03 13:41:50"},
		{"refund_fee": "10.01"},
		{"refund_fee": "0"},
		{"refund_fee": "30", "out_biz_no": "R1"},
		{"refund_fee": "30", "gmt_refund": "2026-09-03 13:41:50"},
		{"refund_amount": "12.00"},
		{"refund_status": "REFUND_SUCCESS"},
		{"send_back_fee": "28.00"},
		{"trade_status": "TRADE_FINISHED", "out_biz_no": "R2"},
		{"trade_status": "WAIT_BUYER_PAY", "gmt_payment": "2026-09-03 13:41:00"},
		{"trade_status": "TRADE_CLOSED"},
		{"trade_status": "TRADE_CLOSED", "gmt_close": "2026-09-03 13:42:00"},
		{"trade_status": "TRADE_CLOSED", "refund_fee": "0", "gmt_close": "2026-09-03 13:42:00", "gmt_payment": "2026-09-03 13:41:00"},
		{"trade_status": "TRADE_CLOSED", "refund_fee": "0", "gmt_close": "2026-09-03 13:42:00", "receipt_amount": "88.00"},
		{"trade_status": "TRADE_CLOSED", "refund_fee": "50", "gmt_refund": "2026-09-03 13:42:00", "out_biz_no": "R1"},
		{"trade_status": "NEW_STATUS"},
		{"notify_type": "future_sync"},
		{"version": "2.0"},
	} {
		form := signedNotice(t, provider, fields)
		ev := verifyOne(t, c, form)
		u, ok := ev.Data.(paykoi.Unresolved)
		if !ok || u.Kind() != paykoi.EventUnresolved || u.Reason == "" ||
			u.Payment == nil || u.Payment.OrderID != "P1" || u.Payment.TradeID != "T1" ||
			u.RawStatus != form.Get("trade_status") || ev.RawType != form.Get("notify_type") ||
			ev.Version != form.Get("version") || (form.Has("out_biz_no") && u.ResourceID != form.Get("out_biz_no")) {
			t.Errorf("%v: did not preserve unresolved references", fields)
		}
		p, err := c.VerifyNotify(form)
		if len(fields) == 1 && fields["trade_status"] == "TRADE_CLOSED" {
			if err != nil || p.Status != paykoi.StatusClosed {
				t.Error("legacy closed status changed")
			}
		} else if !errors.Is(err, paykoi.ErrInvalidResponse) || p != (paykoi.Payment{}) {
			t.Errorf("%v: legacy verifier accepted unresolved event", fields)
		}
	}
	form := signedNotice(t, provider, map[string]string{
		"notify_type": "future_sync", "trade_no": "", "out_trade_no": "", "trade_status": "", "total_amount": "",
	})
	u, ok := verifyOne(t, c, form).Data.(paykoi.Unresolved)
	if !ok || u.Reason != "unknown_type" || u.Payment != nil {
		t.Error("unexpected payment reference for a new notification type")
	}
}

func TestVerifyEventsRejectsInvalid(t *testing.T) {
	c, _, provider := testClient(t)
	check := func(ctx context.Context, input paykoi.WebhookInput, want error) {
		t.Helper()
		batch, err := c.VerifyEvents(ctx, input)
		if !errors.Is(err, want) || !reflect.DeepEqual(batch, paykoi.EventBatch{}) {
			t.Fatalf("expected %v and empty batch, got %v with %d events", want, err, len(batch.Events))
		}
		if strings.Contains(err.Error(), "private") {
			t.Fatal("notification data leaked into error")
		}
	}
	for _, fields := range []map[string]string{
		{"app_id": "456"}, {"seller_id": ""}, {"seller_id": "1234"}, {"auth_app_id": "4321"},
		{"notify_time": ""}, {"notify_type": ""}, {"notify_id": ""}, {"notify_time": "private"},
		{"trade_no": ""}, {"out_trade_no": "invalid!"}, {"trade_status": ""},
		{"total_amount": "0"}, {"total_amount": "100.001"}, {"trans_currency": "USD"},
		{"refund_fee": "-0.01"}, {"refund_fee": "100.01"}, {"refund_fee": "1.001"},
		{"refund_currency": "USD"}, {"out_biz_no": "  "}, {"charset": "GBK"},
		{"gmt_refund": "private"}, {"gmt_payment": "private"}, {"gmt_close": "private"},
		{"msg_method": "alipay.subscription.changed"},
	} {
		t.Run(fmt.Sprint(fields), func(t *testing.T) {
			check(t.Context(), tradeInput(signedNotice(t, provider, fields)), paykoi.ErrInvalidResponse)
		})
	}
	form := signedNotice(t, provider, nil)
	input := tradeInput(form)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, input, context.Canceled)
	input.Method = http.MethodGet
	check(t.Context(), input, paykoi.ErrInvalidResponse)
	for _, contentType := range []string{"", "application/json", "application/x-www-form-urlencoded; charset=gbk"} {
		input = tradeInput(form)
		input.Header.Set("Content-Type", contentType)
		check(t.Context(), input, paykoi.ErrInvalidResponse)
	}
	for _, extra := range []string{"&%ZZ=private", "&total_amount=100.00", "&sign_type=RSA2", "&%61pp_id=12345"} {
		input = tradeInput(form)
		input.Body = append(input.Body, extra...)
		check(t.Context(), input, paykoi.ErrInvalidResponse)
	}
	for key, value := range map[string]string{"total_amount": "10", "sign_type": "RSA", "sign": "private", "subject": "private"} {
		form = signedNotice(t, provider, nil)
		form.Set(key, value)
		check(t.Context(), tradeInput(form), paykoi.ErrInvalidSignature)
	}
}
