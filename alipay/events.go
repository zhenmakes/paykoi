// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/zhenmakes/paykoi"
)

var _ paykoi.EventVerifier = (*Client)(nil)

// VerifyEvents verifies a transaction notification sent to notify_url. Pass
// the original, size-limited POST body. URL parameters are never merged into
// the form. Send the acknowledgement only after reliably handling the event.
func (c *Client) VerifyEvents(ctx context.Context, in paykoi.WebhookInput) (paykoi.EventBatch, error) {
	form, err := notificationForm(ctx, in)
	if err != nil {
		return paykoi.EventBatch{}, err
	}
	event, err := c.verifyTradeForm(form, false)
	if err != nil {
		return paykoi.EventBatch{}, err
	}
	return notificationBatch(event, in), nil
}

func notificationForm(ctx context.Context, in paykoi.WebhookInput) (url.Values, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mediaType, params, err := mime.ParseMediaType(in.Header.Get("Content-Type"))
	if in.Method != http.MethodPost || len(in.Header.Values("Content-Type")) != 1 || err != nil ||
		mediaType != "application/x-www-form-urlencoded" ||
		(params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8")) {
		return nil, fmt.Errorf("%w: expected a UTF-8 form POST", paykoi.ErrInvalidResponse)
	}
	form, err := url.ParseQuery(string(in.Body))
	if err != nil {
		return nil, paykoi.ErrInvalidResponse
	}
	return form, nil
}

func notificationBatch(event paykoi.Event, in paykoi.WebhookInput) paykoi.EventBatch {
	event.ReceivedAt = in.ReceivedAt.UTC()
	return paykoi.EventBatch{
		Events: []paykoi.Event{event},
		Ack: paykoi.Acknowledgement{
			StatusCode: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte("success"),
		},
	}
}

// The signature covers decoded field values, including any unmodified JSON.
func (c *Client) verifyNotification(form url.Values) error {
	for name, values := range form {
		if len(values) != 1 || name == "" || strings.ContainsAny(name, "&=") {
			return paykoi.ErrInvalidResponse
		}
	}
	if form.Get("sign_type") != "RSA2" {
		return paykoi.ErrInvalidSignature
	}
	if c.certs != nil && form.Has("alipay_cert_sn") && form.Get("alipay_cert_sn") == "" {
		return paykoi.ErrInvalidSignature
	}
	if err := c.verify(canonical(form, true), form.Get("sign"), form.Get("alipay_cert_sn")); err != nil {
		return err
	}
	// An ISV app and its verification key can be shared by multiple sellers.
	// Bind the signed envelope to the authorized app and seller before routing
	// any event, including unknown message types and the legacy trade form.
	isv := c.authAppID != ""
	if form.Get("app_id") != c.appID ||
		((isv || form.Has("seller_id")) && form.Get("seller_id") != c.sellerID) ||
		((isv || form.Get("auth_app_id") != "") && form.Get("auth_app_id") != c.expectedAuthAppID()) {
		return fmt.Errorf("%w: application or seller mismatch", paykoi.ErrInvalidResponse)
	}
	if charset := form.Get("charset"); charset != "" && !strings.EqualFold(charset, "utf-8") {
		return fmt.Errorf("%w: unexpected notification charset", paykoi.ErrInvalidResponse)
	}
	return nil
}

func (c *Client) expectedAuthAppID() string {
	if c.authAppID != "" {
		return c.authAppID
	}
	return c.appID
}

// Legacy forms may omit the notification envelope and historically exposed
// a bare TRADE_CLOSED. Both entry points apply the same business checks.
func (c *Client) verifyTradeForm(form url.Values, legacy bool) (paykoi.Event, error) {
	if err := c.verifyNotification(form); err != nil {
		return paykoi.Event{}, err
	}
	if !form.Has("seller_id") || form.Has("msg_method") || form.Has("biz_content") || form.Has("utc_timestamp") {
		return paykoi.Event{}, fmt.Errorf("%w: expected a trade notification", paykoi.ErrInvalidResponse)
	}
	sent, err := parseTime(form.Get("notify_time"))
	if err != nil {
		return paykoi.Event{}, err
	}
	event := paykoi.Event{
		Account: c.account(), Source: "trade_notify", EventID: form.Get("notify_id"),
		RawType: form.Get("notify_type"), Version: form.Get("version"), SentAt: sent,
	}
	if len(event.EventID) > 128 || len(event.RawType) > 64 ||
		(!legacy && (strings.TrimSpace(event.EventID) == "" || event.RawType == "" || sent == nil)) {
		return paykoi.Event{}, fmt.Errorf("%w: invalid notification envelope", paykoi.ErrInvalidResponse)
	}
	if event.RawType != "" && event.RawType != "trade_status_sync" {
		return unresolvedTrade(event, form, "unknown_type"), nil
	}
	if event.Version != "" && event.Version != "1.0" {
		return unresolvedTrade(event, form, "unknown_version"), nil
	}
	tx := transaction{
		OrderID: form.Get("out_trade_no"), TradeID: form.Get("trade_no"),
		Total: json.Number(form.Get("total_amount")), Currency: form.Get("trans_currency"),
		Status: form.Get("trade_status"),
	}
	p, err := tx.payment()
	if err != nil {
		return paykoi.Event{}, err
	}
	if p.Status == paykoi.StatusUnknown {
		return unresolvedTrade(event, form, "unknown_status"), nil
	}
	return classifyTrade(event, form, snapshot(p, event.Account), legacy)
}

func unresolvedTrade(event paykoi.Event, form url.Values, reason string) paykoi.Event {
	u := paykoi.Unresolved{Reason: reason, RawStatus: form.Get("trade_status")}
	ref := paykoi.PaymentRef{OrderID: form.Get("out_trade_no"), TradeID: form.Get("trade_no")}
	if ref.OrderID != "" || ref.TradeID != "" {
		u.Payment, u.ResourceType, u.ResourceID = &ref, "payment", ref.TradeID
	}
	if id := form.Get("out_biz_no"); id != "" {
		u.ResourceType, u.ResourceID = "operation", id
	}
	event.Data = u
	return event
}

func classifyTrade(event paykoi.Event, form url.Values, p paykoi.PaymentSnapshot, legacy bool) (paykoi.Event, error) {
	paid, err := parseTime(form.Get("gmt_payment"))
	if err != nil {
		return paykoi.Event{}, err
	}
	closed, err := parseTime(form.Get("gmt_close"))
	if err != nil {
		return paykoi.Event{}, err
	}
	refunded, err := parseTime(form.Get("gmt_refund"))
	if err != nil {
		return paykoi.Event{}, err
	}
	var total *paykoi.Amount
	if currency := form.Get("refund_currency"); currency != "" && currency != paykoi.CNY {
		return paykoi.Event{}, fmt.Errorf("%w: unexpected refund currency", paykoi.ErrInvalidResponse)
	}
	if form.Has("refund_fee") {
		fen, ok := parseNonnegativeFen(form.Get("refund_fee"))
		if !ok || fen > p.Amount.Minor {
			return paykoi.Event{}, fmt.Errorf("%w: invalid refund total", paykoi.ErrInvalidResponse)
		}
		total = &paykoi.Amount{Minor: fen, Currency: paykoi.CNY}
	}

	// out_biz_no is also sent for a split. A partial refund can still carry
	// TRADE_SUCCESS. Only all three refund fields identify the operation.
	requestID := form.Get("out_biz_no")
	if requestID != "" && !validRefundRequestID(requestID) {
		return paykoi.Event{}, fmt.Errorf("%w: invalid operation ID", paykoi.ErrInvalidResponse)
	}
	if form.Has("out_request_no") || form.Has("refund_status") || form.Has("refund_amount") {
		return unresolvedTrade(event, form, "ambiguous_operation"), nil
	}
	if requestID != "" && refunded != nil && total != nil && total.Minor > 0 {
		if p.State == paykoi.PaymentPending || (p.RawStatus == "TRADE_CLOSED" && total.Minor != p.Amount.Minor) {
			return unresolvedTrade(event, form, "ambiguous_status"), nil
		}
		event.OccurredAt = refunded
		event.Data = paykoi.RefundChanged{Refund: paykoi.Refund{
			Account: event.Account, Ref: paykoi.RefundRef{Payment: p.Ref, RequestID: requestID},
			State: paykoi.OperationSucceeded, RefundedTotal: total, SucceededAt: refunded,
		}}
		return event, nil
	}
	if form.Has("out_biz_no") || form.Has("gmt_refund") || form.Has("send_back_fee") || form.Has("refund_currency") {
		return unresolvedTrade(event, form, "ambiguous_operation"), nil
	}

	if (p.RawStatus == "TRADE_CLOSED" || p.RawStatus == "WAIT_BUYER_PAY") && (paid != nil || conflictsWithUnpaid(form)) {
		return unresolvedTrade(event, form, "ambiguous_status"), nil
	}
	switch p.RawStatus {
	case "TRADE_CLOSED":
		// A full refund can also close a trade. Only a zero refund total
		// together with the close time supports an unpaid closure.
		bare := legacy && closed == nil && total == nil
		unpaid := closed != nil && total != nil && total.Minor == 0
		if !bare && !unpaid {
			return unresolvedTrade(event, form, "ambiguous_status"), nil
		}
		p.State, p.Refunded, event.OccurredAt = paykoi.PaymentClosed, total, closed
	case "WAIT_BUYER_PAY":
		if closed != nil || total != nil {
			return unresolvedTrade(event, form, "ambiguous_status"), nil
		}
		event.OccurredAt, err = parseTime(form.Get("gmt_create"))
		if err != nil {
			return paykoi.Event{}, err
		}
	case "TRADE_SUCCESS", "TRADE_FINISHED":
		if total != nil || form.Get("additional_status") != "" || (p.RawStatus == "TRADE_SUCCESS" && closed != nil) {
			return unresolvedTrade(event, form, "ambiguous_status"), nil
		}
		p.PaidAt, event.OccurredAt = paid, paid
		if p.RawStatus == "TRADE_FINISHED" {
			event.OccurredAt = closed
		}
	}
	event.Data = paykoi.PaymentChanged{Payment: p}
	return event, nil
}

// A positive buyer payment or seller receipt conflicts with unpaid status.
func conflictsWithUnpaid(form url.Values) bool {
	for _, name := range []string{"buyer_pay_amount", "receipt_amount"} {
		if !form.Has(name) {
			continue
		}
		if fen, ok := parseNonnegativeFen(form.Get(name)); !ok || fen != 0 {
			return true
		}
	}
	return false
}
