// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhenmakes/paykoi"
)

// Messages verifies standard v1.1 application gateway messages on a separate
// endpoint from notify_url. An ISV requires both auth_app_id and seller_id
// on the signed form. A subscription change never confirms a payment.
func (c *Client) Messages() paykoi.EventVerifier {
	return messageVerifier{client: c}
}

type messageVerifier struct{ client *Client }

func (m messageVerifier) VerifyEvents(ctx context.Context, in paykoi.WebhookInput) (paykoi.EventBatch, error) {
	form, err := notificationForm(ctx, in)
	if err != nil {
		return paykoi.EventBatch{}, err
	}
	if err := m.client.verifyNotification(form); err != nil {
		return paykoi.EventBatch{}, err
	}
	for _, key := range []string{"notify_type", "notify_time", "trade_status", "trade_no", "out_trade_no", "out_biz_no", "total_amount", "refund_fee", "gmt_refund"} {
		if form.Has(key) {
			return paykoi.EventBatch{}, fmt.Errorf("%w: unexpected trade fields", paykoi.ErrInvalidResponse)
		}
	}
	event := paykoi.Event{
		Account: m.client.account(), Source: "app_gateway", EventID: form.Get("notify_id"),
		RawType: form.Get("msg_method"), Version: form.Get("version"),
	}
	stamp, content := form.Get("utc_timestamp"), form.Get("biz_content")
	ms, err := strconv.ParseUint(stamp, 10, 64)
	if err != nil || len(stamp) != 13 || strings.TrimSpace(event.EventID) == "" || len(event.EventID) > 50 ||
		strings.TrimSpace(event.RawType) == "" || len(event.RawType) > 100 || event.Version == "" ||
		form.Get("charset") == "" || content == "" {
		return paykoi.EventBatch{}, fmt.Errorf("%w: invalid message envelope", paykoi.ErrInvalidResponse)
	}
	sent := time.UnixMilli(int64(ms)).UTC()
	event.SentAt = &sent
	if event.Version == "1.1" && event.RawType == "alipay.trade.subscription.changed" {
		if err := m.client.subscriptionChange(&event, []byte(content)); err != nil {
			return paykoi.EventBatch{}, err
		}
		return notificationBatch(event, in), nil
	}
	// Unknown schemas can be opaque. If a business object is present, its
	// account fields must still agree with the authenticated envelope.
	if strings.HasPrefix(strings.TrimSpace(content), "{") {
		if err := m.client.decodeMessage([]byte(content), nil); err != nil {
			return paykoi.EventBatch{}, err
		}
	}
	if event.Version != "1.1" {
		event.Data = paykoi.Unresolved{Reason: "unknown_version"}
	} else {
		event.Data = paykoi.Unresolved{Reason: "unknown_type"}
	}
	return notificationBatch(event, in), nil
}

func (c *Client) subscriptionChange(event *paykoi.Event, content []byte) error {
	var msg struct {
		Change       string          `json:"change_type"`
		ChangedAt    string          `json:"change_date"`
		OrderID      string          `json:"out_trade_no"`
		TradeID      string          `json:"trade_no"`
		Subscription json.RawMessage `json:"subscription"`
	}
	if err := c.decodeMessage(content, &msg); err != nil {
		return err
	}
	when, err := parseTime(msg.ChangedAt)
	if err != nil {
		return err
	}
	event.OccurredAt = when
	change := paykoi.SubscriptionChanged{Change: msg.Change}
	// order_no identifies a subscription payment request, not the merchant
	// payment order. Keep only explicit links to the related transaction.
	if msg.OrderID != "" || msg.TradeID != "" {
		change.RelatedPayment = &paykoi.PaymentRef{OrderID: msg.OrderID, TradeID: msg.TradeID}
	}
	raw := msg.Subscription
	if len(raw) != 0 && raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return paykoi.ErrInvalidResponse
		}
		raw = []byte(text)
	}
	var sub struct {
		ID     string `json:"subscription_id"`
		State  string `json:"subscription_status"`
		End    string `json:"current_period_end"`
		Cancel *bool  `json:"cancel_at_period_end"`
	}
	if len(raw) != 0 && string(raw) != "null" {
		if err := c.decodeMessage(raw, &sub); err != nil {
			return err
		}
	}
	unresolved := paykoi.Unresolved{
		ResourceType: "subscription", ResourceID: sub.ID, Payment: change.RelatedPayment, RawStatus: msg.Change,
	}
	if strings.TrimSpace(sub.ID) == "" {
		unresolved.Reason = "missing_reference"
		event.Data = unresolved
		return nil
	}
	switch msg.Change {
	case "active", "period_extend", "item_update", "cancel", "item_downgrade", "item_cancel_revert", "cancel_at_period_end", "trialing":
		change.SubscriptionID, change.State, change.CancelAtPeriodEnd = sub.ID, sub.State, sub.Cancel
		change.PeriodEnd, err = parseTime(sub.End)
		if err != nil {
			return err
		}
		event.Data = change
	default:
		unresolved.Reason = "unknown_change"
		event.Data = unresolved
	}
	return nil
}

// Check each consumed object separately, including the nested subscription.
func (c *Client) decodeMessage(data []byte, out any) error {
	fields, err := object(data)
	if err != nil {
		return err
	}
	for key, expected := range map[string]string{
		"app_id": c.appID, "seller_id": c.sellerID, "auth_app_id": c.expectedAuthAppID(),
	} {
		if raw := fields[key]; raw != nil {
			var id string
			if json.Unmarshal(raw, &id) != nil || id != expected {
				return fmt.Errorf("%w: message account mismatch", paykoi.ErrInvalidResponse)
			}
		}
	}
	if out != nil && json.Unmarshal(data, out) != nil {
		return paykoi.ErrInvalidResponse
	}
	return nil
}
