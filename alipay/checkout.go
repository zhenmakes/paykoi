// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"fmt"
	"time"

	"github.com/zhenmakes/paykoi"
)

var _ paykoi.Starter = (*Client)(nil)

// AppOrder contains the signed order string for Alipay's mobile SDK.
// Pass it unchanged to the SDK configured for the same environment.
type AppOrder struct{ OrderString string }

func (AppOrder) ActionKind() string { return "sdk" }

// Start prepares a desktop website redirect locally. Alipay uses OrderID
// to identify the order and does not accept a separate idempotency key.
func (c *Client) Start(ctx context.Context, req paykoi.StartRequest) (paykoi.CheckoutSession, error) {
	redirect, err := c.desktop(ctx, req)
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	return c.session(req.Order, redirect), nil
}

func (c *Client) desktop(ctx context.Context, req paykoi.StartRequest) (paykoi.Redirect, error) {
	params, err := c.checkoutString(ctx, req, "alipay.trade.page.pay", "FAST_INSTANT_TRADE_PAY")
	if err != nil {
		return paykoi.Redirect{}, err
	}
	return paykoi.Redirect{URL: c.environment.gateway() + "?" + params}, nil
}

// StartWAP prepares a mobile website redirect locally.
func (c *Client) StartWAP(ctx context.Context, req paykoi.StartRequest) (paykoi.CheckoutSession, error) {
	params, err := c.checkoutString(ctx, req, "alipay.trade.wap.pay", "QUICK_WAP_WAY")
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	return c.session(req.Order, paykoi.Redirect{URL: c.environment.gateway() + "?" + params}), nil
}

// StartApp prepares an AppOrder locally. The mobile SDK handles the return
// to the application, so leave Order.ReturnURL empty.
func (c *Client) StartApp(ctx context.Context, req paykoi.StartRequest) (paykoi.CheckoutSession, error) {
	if req.Order.ReturnURL != "" {
		return paykoi.CheckoutSession{}, fmt.Errorf("%w: app checkout has no return URL", paykoi.ErrUnsupported)
	}
	params, err := c.checkoutString(ctx, req, "alipay.trade.app.pay", "QUICK_MSECURITY_PAY")
	if err != nil {
		return paykoi.CheckoutSession{}, err
	}
	return c.session(req.Order, AppOrder{OrderString: params}), nil
}

// All three products sign the unescaped V2 fields before form encoding.
func (c *Client) checkoutString(ctx context.Context, req paykoi.StartRequest, method, product string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// V2 local checkout returns every signed parameter to the buyer.
	if c.authAppID != "" || c.appAuthToken != "" {
		return "", fmt.Errorf("%w: delegated checkout requires a server-side product such as StartQR", paykoi.ErrUnsupported)
	}
	if req.IdempotencyKey != "" {
		return "", fmt.Errorf("%w: separate checkout idempotency key", paykoi.ErrUnsupported)
	}
	now := time.Now()
	biz, err := checkoutParams(req.Order, now)
	if err != nil {
		return "", err
	}
	biz["product_code"] = product
	form, err := c.signedForm(method, now, biz, req.Order.NotifyURL, req.Order.ReturnURL)
	if err != nil {
		return "", err
	}
	return form.Encode(), nil
}

func (c *Client) session(req paykoi.CreateRequest, next paykoi.Action) paykoi.CheckoutSession {
	session := paykoi.CheckoutSession{
		Account: c.account(),
		Ref:     paykoi.PaymentRef{OrderID: req.OrderID},
		Next:    next,
	}
	if !req.ExpiresAt.IsZero() {
		expiry := req.ExpiresAt.UTC().Truncate(time.Second)
		session.ExpiresAt = &expiry
	}
	return session
}
