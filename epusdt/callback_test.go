// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package epusdt

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
)

const (
	txHash  = "000000000000000000000000000000000000000000000000000000000000ABCD"
	digest  = "53dfb961c11598ca64c8468e1bfd440555143ba95c1e212081b0058414130d3b"
	success = `{"pid":"1000","trade_id":"20260523171652123456001","order_id":"ORD202605230001",
		"amount":100.00,"actual_amount":14.2900,"receive_address":"TTestTronAddress001",
		"token":"USDT","block_transaction_id":"` + txHash + `","signature":"` + digest + `","status":2}`
)

func input(body string) paykoi.WebhookInput {
	return paykoi.WebhookInput{Method: "POST", Header: http.Header{"Content-Type": {"application/json; charset=UTF-8"}}, Body: []byte(body)}
}

func TestCallbackVector(t *testing.T) {
	c := client(t, nil)
	// The documentation uses a shortened example hash. Check its HMAC
	// separately, then verify a full hash with an independent fixed signature.
	fields, err := decodeFields([]byte(success))
	if err != nil {
		t.Fatal(err)
	}
	fields["amount"], fields["actual_amount"] = json.Number("100"), json.Number("14.29")
	fields["block_transaction_id"] = "0xabc123..."
	if c.signature(fields) != "498975a97bc34563bdb14df53fc18054645df9684d6c67d9b9dd90ec62be1018" {
		t.Fatal("GMPay callback differs from the official vector")
	}
	in := input(success)
	got, err := c.VerifyCallback(t.Context(), in)
	if err != nil || got.PID != "1000" || got.TradeID != tradeID || got.OrderID != order().OrderID ||
		got.Amount != order().Amount || got.ActualAmount != "14.29" || got.ReceiveAddress != "TTestTronAddress001" ||
		got.BlockTransactionID != strings.ToLower(txHash) || got.Ack.StatusCode != 200 ||
		got.Ack.ContentType != "text/plain; charset=utf-8" || string(got.Ack.Body) != "ok" {
		t.Fatalf("callback = %+v, %v", got, err)
	}
	if string(in.Body) != success {
		t.Fatal("callback body was mutated")
	}
}

func TestCallbackAuthentication(t *testing.T) {
	c := client(t, nil)
	for old, changed := range map[string]string{
		"1000": "other", tradeID: "other", order().OrderID: "other", "100.00": "100.01",
		"14.2900": "14.2901", "TTestTronAddress001": "TTestTronAddress002", "USDT": "TRX",
		txHash: strings.ToLower(txHash), `"status":2`: `"status":1`, digest: strings.ToUpper(digest),
		`"signature"`: `"fake":"x","signature"`,
	} {
		got, err := c.VerifyCallback(t.Context(), input(strings.Replace(success, old, changed, 1)))
		if !errors.Is(err, paykoi.ErrInvalidSignature) || got.Ack.StatusCode != 0 {
			t.Errorf("tampered %q: %v", old, err)
		}
	}
}

func TestSignedCallbackSemantics(t *testing.T) {
	c := client(t, nil)
	for key, value := range map[string]any{
		"status": 5, "token": "USDC", "pid": "other", "network": "ethereum",
		"trade_id": "a/b", "order_id": "a&b", "block_transaction_id": "0xabc123...",
		"receive_address": "OKPAY", "amount": json.Number("100.0000000000000001"),
		"actual_amount": json.Number("0.0000001"), "payment_type": "Epay",
		"currency": "CNY", "extension": "",
	} {
		fields, _ := decodeFields([]byte(success))
		fields["amount"], fields["actual_amount"] = json.Number("100"), json.Number("14.29")
		fields[key] = value
		fields["signature"] = c.signature(fields)
		raw, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.VerifyCallback(t.Context(), input(string(raw)))
		if err == nil || got.Ack.StatusCode != 0 {
			t.Errorf("accepted invalid signed %s", key)
		}
	}
	fields, _ := decodeFields([]byte(success))
	fields["amount"], fields["actual_amount"] = json.Number("100"), json.Number("14.29")
	fields["network"] = "tron"
	fields["signature"] = c.signature(fields)
	body, _ := json.Marshal(fields)
	if _, err := c.VerifyCallback(t.Context(), input(string(body))); err != nil {
		t.Errorf("signed TRON network: %v", err)
	}
}

func TestAmbiguousCallback(t *testing.T) {
	c := client(t, nil)
	for _, raw := range []string{
		success + "{}", success + strings.Repeat(" ", maxBody), "[]", "{", "",
		strings.Replace(success, `"status":2`, `"status":1,"status":2`, 1),
		strings.Replace(success, `"status":2`, `"Status":1,"status":2`, 1),
		strings.Replace(success, `"status":2`, `"status":"2"`, 1),
		strings.Replace(success, "100.00", `"100"`, 1),
		strings.Replace(success, "100.00", `100.00000000000000000000000001`, 1),
		strings.Replace(success, "100.00", `92233720368547758.08`, 1),
		strings.Replace(success, "14.2900", `14.29000000000000000000001`, 1),
		strings.Replace(success, "14.2900", `-1`, 1),
		strings.Replace(success, "14.2900", `0`, 1),
		strings.Replace(success, "14.2900", `null`, 1),
		strings.Replace(success, "14.2900", `[]`, 1),
	} {
		if got, err := c.VerifyCallback(t.Context(), input(raw)); err == nil || got.Ack.StatusCode != 0 {
			t.Error("malformed callback acknowledged")
		}
	}
	for _, mutate := range []func(*paykoi.WebhookInput){
		func(in *paykoi.WebhookInput) { in.Method = "GET" },
		func(in *paykoi.WebhookInput) { in.Header = nil },
		func(in *paykoi.WebhookInput) { in.Header.Set("Content-Type", "text/plain") },
		func(in *paykoi.WebhookInput) { in.Header.Add("Content-Type", "application/json") },
	} {
		in := input(success)
		mutate(&in)
		if _, err := c.VerifyCallback(t.Context(), in); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Errorf("invalid callback transport: %v", err)
		}
	}
}
