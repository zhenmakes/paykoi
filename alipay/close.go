// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"fmt"

	"github.com/zhenmakes/paykoi"
)

var _ paykoi.Closer = (*Client)(nil)

// Alipay gives trade_no precedence over out_trade_no. Check their association
// before a write, since validating its response would be too late. The lookup
// does not decide whether a write (including a retry) should succeed.
func (c *Client) checkWriteRef(ctx context.Context, ref paykoi.PaymentRef, biz map[string]string) error {
	if ref.OrderID != "" && ref.TradeID != "" {
		if _, err := c.Lookup(ctx, ref); err != nil {
			return err
		}
		delete(biz, "out_trade_no")
		biz["trade_no"] = ref.TradeID
	}
	return nil
}

// Close asks Alipay to close an unpaid trade. It never issues a refund.
// If payment races with closing, use Lookup to reconcile the trade.
func (c *Client) Close(ctx context.Context, req paykoi.CloseRequest) (paykoi.OperationResult, error) {
	result := paykoi.OperationResult{Account: c.account(), Ref: req.Ref, State: paykoi.OperationUnknown}
	if req.IdempotencyKey != "" {
		return result, fmt.Errorf("%w: Alipay close has no idempotency key", paykoi.ErrUnsupported)
	}
	biz, err := paymentParams(req.Ref)
	if err != nil {
		return result, err
	}
	if err := c.checkWriteRef(ctx, req.Ref, biz); err != nil {
		return result, err
	}
	var response struct {
		Code    string `json:"code"`
		OrderID string `json:"out_trade_no"`
		TradeID string `json:"trade_no"`
	}
	if err := c.call(ctx, "alipay.trade.close", biz, &response); err != nil {
		return result, err
	}
	ref, err := matchPayment(req.Ref, response.OrderID, response.TradeID)
	if err != nil {
		return result, err
	}
	result.Ref, result.State, result.RawStatus = ref, paykoi.OperationSucceeded, response.Code
	return result, nil
}
