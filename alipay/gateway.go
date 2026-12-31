// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

// APIError contains only the codes of an authenticated error response.
// It does not establish the final outcome of a payment or refund.
type APIError struct {
	Code    string
	SubCode string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("alipay: request rejected (code %q, subcode %q)", e.Code, e.SubCode)
}

const maxBody = 1 << 20

// call sends a single request. The caller controls retries and reconciliation.
func (c *Client) call(ctx context.Context, method string, biz map[string]string, out any) error {
	return c.callWithNotify(ctx, method, biz, "", out)
}

func (c *Client) callWithNotify(ctx context.Context, method string, biz map[string]string, notifyURL string, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	isAuthorization := method == tokenMethod || method == grantQueryMethod
	sensitive := isAuthorization || c.authAppID != "" || method == barcodeMethod
	if isAuthorization != (c.sellerID == "") {
		return ErrInvalidGrant
	}
	if c.authAppID != "" || c.appAuthToken != "" {
		if isAuthorization || !accountID.MatchString(c.authAppID) || !validToken(c.appAuthToken) ||
			(!c.grantEnd.IsZero() && !time.Now().Before(c.grantEnd)) {
			return ErrInvalidGrant
		}
	}
	var req *http.Request
	var err error
	switch c.protocol {
	case V2:
		form, errForm := c.signedForm(method, time.Now(), biz, notifyURL, "")
		if errForm != nil {
			return errForm
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, c.environment.gateway(), strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
		}
	case V3:
		req, err = c.v3Request(ctx, method, biz, notifyURL)
	default:
		return paykoi.ErrInvalidRequest
	}
	if err != nil {
		return err
	}
	res, err := c.httpClient.Do(req)
	if err != nil {
		if sensitive {
			return privateTransportError(err)
		}
		return fmt.Errorf("alipay: %s: %w", method, err)
	}
	defer res.Body.Close()
	if c.protocol == V2 && res.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: HTTP status %d", paykoi.ErrInvalidResponse, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		if sensitive {
			return privateTransportError(err)
		}
		return fmt.Errorf("alipay: read response: %w", err)
	}
	if len(body) > maxBody {
		return fmt.Errorf("%w: response too large", paykoi.ErrInvalidResponse)
	}
	if c.protocol == V3 {
		if err = c.verifyV3(res.Header, body); err != nil {
			return err
		}
	} else {
		body, err = c.unwrapV2(method, body)
		if err != nil {
			return err
		}
	}
	err = c.decodeResult(body, res.StatusCode, out)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	if sensitive {
		// Do not surface a code that echoes a request credential.
		for _, value := range []string{c.appAuthToken, biz["app_auth_token"], biz["code"], biz["refresh_token"], biz["auth_code"]} {
			if value == "" {
				continue
			}
			if containsCredential(apiErr.Code, value) || containsCredential(apiErr.SubCode, value) {
				return paykoi.ErrInvalidResponse
			}
		}
	}
	// These two methods can include a payment reference (10003) or
	// retry_flag on signed, account-checked non-success responses.
	if method == barcodeMethod || method == "alipay.trade.cancel" {
		if json.Unmarshal(body, out) != nil {
			return paykoi.ErrInvalidResponse
		}
	}
	return err
}

func containsCredential(code, value string) bool {
	decoded, err := url.QueryUnescape(code)
	return strings.Contains(code, value) || (err == nil && strings.Contains(decoded, value))
}

// A transport error can include the request URL or part of a sensitive body.
func privateTransportError(err error) error {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.Is(err, context.Canceled):
		return context.Canceled
	default:
		return fmt.Errorf("%w: communication with Alipay failed", paykoi.ErrInvalidResponse)
	}
}

// object keeps original value bytes for RSA2 and rejects ambiguous field
// names. All trade fields consumed here are at the top level of each object.
func object(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, paykoi.ErrInvalidResponse
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, paykoi.ErrInvalidResponse
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok || key == "" {
			return nil, paykoi.ErrInvalidResponse
		}
		// Go matches struct tags case-insensitively. Normalize through
		// uppercase to catch long s (ſ), which also matches an ASCII S.
		folded := strings.ToLower(strings.ToUpper(key))
		if fields[folded] != nil {
			return nil, paykoi.ErrInvalidResponse
		}
		var raw json.RawMessage
		if dec.Decode(&raw) != nil {
			return nil, paykoi.ErrInvalidResponse
		}
		fields[folded] = raw
	}
	return fields, nil
}

func (c *Client) unwrapV2(method string, body []byte) ([]byte, error) {
	envelope, err := object(body)
	if err != nil {
		return nil, err
	}
	raw := envelope[strings.ReplaceAll(method, ".", "_")+"_response"]
	if len(raw) == 0 {
		return nil, paykoi.ErrInvalidResponse
	}
	var sig string
	if json.Unmarshal(envelope["sign"], &sig) != nil || sig == "" {
		return nil, paykoi.ErrInvalidSignature
	}
	var sn string
	if c.certs != nil && (json.Unmarshal(envelope["alipay_cert_sn"], &sn) != nil || sn == "") {
		return nil, paykoi.ErrInvalidSignature
	}
	if err := c.verify(raw, sig, sn); err != nil {
		return nil, err
	}
	return raw, nil
}

func (c *Client) decodeResult(body []byte, status int, out any) error {
	fields, err := object(body)
	if err != nil {
		return err
	}
	var result struct {
		Code      string `json:"code"`
		SubCode   string `json:"sub_code"`
		AppID     string `json:"app_id"`
		AuthAppID string `json:"auth_app_id"`
		SellerID  string `json:"seller_id"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return paykoi.ErrInvalidResponse
	}
	if (fields["app_id"] != nil && result.AppID != c.appID) ||
		(fields["seller_id"] != nil && result.SellerID != c.sellerID) ||
		(c.sellerID != "" && fields["auth_app_id"] != nil && result.AuthAppID != c.expectedAuthAppID()) {
		return fmt.Errorf("%w: application or seller mismatch", paykoi.ErrInvalidResponse)
	}
	// V2 uses an in-band success code. V3 success is an HTTP 200 and a
	// direct business object. Never accept a V2-shaped success on V3.
	if c.protocol == V2 && result.Code == "" {
		return paykoi.ErrInvalidResponse
	}
	if c.protocol == V3 && (status != http.StatusOK || fields["code"] != nil) {
		if result.Code == "" || result.Code == "10000" {
			return paykoi.ErrInvalidResponse
		}
		return &APIError{Code: result.Code, SubCode: result.SubCode}
	}
	if c.protocol == V2 && result.Code != "10000" {
		return &APIError{Code: result.Code, SubCode: result.SubCode}
	}
	if json.Unmarshal(body, out) != nil {
		return paykoi.ErrInvalidResponse
	}
	return nil
}

func (c *Client) v3Request(ctx context.Context, method string, biz map[string]string, notifyURL string) (*http.Request, error) {
	path := "/v3/" + strings.ReplaceAll(method, ".", "/")
	verb := http.MethodPost
	var body []byte
	if method == grantQueryMethod || method == billMethod {
		verb = http.MethodGet
		query := make(url.Values, len(biz))
		for key, value := range biz {
			query.Set(key, value)
		}
		path += "?" + query.Encode()
	} else {
		if notifyURL != "" {
			biz["notify_url"] = notifyURL
		}
		data, err := json.Marshal(biz)
		if err != nil {
			return nil, err
		}
		body = data
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	now := time.Now()
	auth := "app_id=" + c.appID
	var rootSN string
	if c.certs != nil {
		certs, err := c.certs.forSigning(now)
		if err != nil {
			return nil, err
		}
		auth += ",app_cert_sn=" + certs.appSN
		rootSN = certs.rootSN
	}
	auth += ",nonce=" + hex.EncodeToString(nonce[:]) + ",timestamp=" + strconv.FormatInt(now.UnixMilli(), 10)
	signed := auth + "\n" + verb + "\n" + path + "\n" + string(body) + "\n"
	if c.appAuthToken != "" {
		signed += c.appAuthToken + "\n"
	}
	signature, err := c.sign([]byte(signed))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, verb, c.environment.host()+path, bytes.NewReader(body))
	if err != nil {
		return nil, paykoi.ErrInvalidRequest
	}
	req.Header.Set("Authorization", "ALIPAY-SHA256withRSA "+auth+",sign="+signature)
	if rootSN != "" {
		req.Header.Set("Alipay-Root-Cert-Sn", rootSN)
	}
	if c.appAuthToken != "" {
		req.Header.Set("Alipay-App-Auth-Token", c.appAuthToken)
	}
	if verb == http.MethodPost {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	req.Header.Set("Accept", "application/json")
	return req, nil
}

func (c *Client) verifyV3(h http.Header, body []byte) error {
	for _, name := range []string{"Alipay-Timestamp", "Alipay-Nonce", "Alipay-Signature"} {
		if len(h.Values(name)) != 1 || h.Get(name) == "" || strings.ContainsAny(h.Get(name), "\r\n") {
			return paykoi.ErrInvalidSignature
		}
	}
	stamp := h.Get("Alipay-Timestamp")
	ms, err := strconv.ParseInt(stamp, 10, 64)
	// Local freshness policy for synchronous responses only.
	if err != nil || len(stamp) != 13 || time.Since(time.UnixMilli(ms)).Abs() > 5*time.Minute {
		return paykoi.ErrInvalidSignature
	}
	signed := stamp + "\n" + h.Get("Alipay-Nonce") + "\n" + string(body) + "\n"
	if sns := h.Values("Alipay-Sn"); c.certs != nil && (len(sns) > 1 || len(sns) == 1 && sns[0] == "") {
		return paykoi.ErrInvalidSignature
	}
	return c.verify([]byte(signed), h.Get("Alipay-Signature"), h.Get("Alipay-Sn"))
}
