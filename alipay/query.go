// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/zhenmakes/paykoi"
)

// APIError carries only the provider's error codes from an authenticated
// response. It does not establish that a payment failed.
type APIError struct {
	Code    string
	SubCode string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("alipay: query rejected (code %q, subcode %q)", e.Code, e.SubCode)
}

// Query asks the sandbox about a merchant order. On error, including a
// timeout, the result is unknown. Do not mark the order as failed.
func (c *Client) Query(ctx context.Context, id string) (paykoi.Payment, error) {
	unknown := paykoi.Payment{OrderID: id, Status: paykoi.StatusUnknown}
	if !orderID.MatchString(id) {
		return unknown, fmt.Errorf("%w: invalid order ID", paykoi.ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return unknown, err
	}
	form, err := c.signedForm("alipay.trade.query", time.Now(), map[string]string{"out_trade_no": id}, "", "")
	if err != nil {
		return unknown, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, SandboxGateway, strings.NewReader(form.Encode()))
	if err != nil {
		return unknown, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	res, err := c.httpClient.Do(req)
	if err != nil {
		return unknown, fmt.Errorf("alipay: query: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return unknown, fmt.Errorf("%w: query HTTP status %d", paykoi.ErrInvalidResponse, res.StatusCode)
	}
	const maxBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return unknown, fmt.Errorf("alipay: read query: %w", err)
	}
	if len(body) > maxBytes {
		return unknown, fmt.Errorf("%w: query too large", paykoi.ErrInvalidResponse)
	}
	payment, err := c.verifyQuery(body, id)
	if err != nil {
		return unknown, err
	}
	return payment, nil
}

func (c *Client) verifyQuery(body []byte, id string) (paykoi.Payment, error) {
	// The signature covers the original JSON value, including spacing and escapes.
	var envelope struct {
		Response json.RawMessage `json:"alipay_trade_query_response"`
		Sign     string          `json:"sign"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil || len(envelope.Response) == 0 {
		return paykoi.Payment{}, paykoi.ErrInvalidResponse
	}
	if err := c.verify(envelope.Response, envelope.Sign); err != nil {
		return paykoi.Payment{}, err
	}
	var result struct {
		transaction
		Code     string `json:"code"`
		SubCode  string `json:"sub_code"`
		AppID    string `json:"app_id"`
		SellerID string `json:"seller_id"`
	}
	if err := json.Unmarshal(envelope.Response, &result); err != nil || result.Code == "" {
		return paykoi.Payment{}, paykoi.ErrInvalidResponse
	}
	if result.Code != "10000" {
		return paykoi.Payment{}, &APIError{Code: result.Code, SubCode: result.SubCode}
	}
	if result.OrderID != id || (result.AppID != "" && result.AppID != c.appID) ||
		(result.SellerID != "" && result.SellerID != c.sellerID) {
		return paykoi.Payment{}, fmt.Errorf("%w: order, application or seller mismatch", paykoi.ErrInvalidResponse)
	}
	return result.payment()
}
