// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhenmakes/paykoi"
	"github.com/zhenmakes/paykoi/alipay"
)

func TestSandboxConfig(t *testing.T) {
	dir := t.TempDir()
	env := map[string]string{}
	get := func(key string) string { return env[key] }
	file := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	env["ALIPAY_PUBLIC_KEY_FILE"] = file("public")
	env["ALIPAY_PRIVATE_KEY_FILE"] = file("private")
	cfg, opts, err := sandboxConfig(get)
	if err != nil || cfg.PrivateKey != "private" || cfg.AlipayPublicKey != "public" || opts.Environment != alipay.Sandbox || opts.Protocol != alipay.V2 || opts.Certificates != nil {
		t.Fatalf("public key configuration: %v", err)
	}
	env["ALIPAY_APP_CERT_FILE"] = file("app")
	if _, _, err := sandboxConfig(get); err == nil {
		t.Fatal("partial certificate configuration accepted")
	}
	env["ALIPAY_PUBLIC_CERT_FILE"] = file("alipay")
	env["ALIPAY_ROOT_CERT_FILE"] = file("roots")
	if _, _, err := sandboxConfig(get); err == nil {
		t.Fatal("mixed key and certificate modes accepted")
	}
	delete(env, "ALIPAY_PUBLIC_KEY_FILE")
	env["ALIPAY_PROTOCOL"] = "v3"
	cfg, opts, err = sandboxConfig(get)
	if err != nil || cfg.AlipayPublicKey != "" || opts.Environment != alipay.Sandbox || opts.Protocol != alipay.V3 || opts.Certificates == nil ||
		string(opts.Certificates.App) != "app" || string(opts.Certificates.Alipay) != "alipay" || string(opts.Certificates.Root) != "roots" {
		t.Fatalf("certificate configuration: %v", err)
	}
	env["ALIPAY_ENVIRONMENT"] = "production"
	if _, _, err := sandboxConfig(get); err == nil {
		t.Fatal("production is not available in the demo")
	}
}

type checkoutFixture struct {
	order   paykoi.CreateRequest
	paid    bool
	refunds []paykoi.RefundRequest
}

func (f *checkoutFixture) Create(_ context.Context, req paykoi.CreateRequest) (paykoi.Checkout, error) {
	f.order = req
	return paykoi.Checkout{RedirectURL: "https://checkout.example"}, nil
}

func (f *checkoutFixture) Lookup(_ context.Context, ref paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
	p := paykoi.PaymentSnapshot{State: paykoi.PaymentPending, Ref: ref, Amount: f.order.Amount}
	if f.paid {
		p.State = paykoi.PaymentPaid
	}
	return p, nil
}

func (f *checkoutFixture) Close(_ context.Context, req paykoi.CloseRequest) (paykoi.OperationResult, error) {
	return paykoi.OperationResult{Ref: req.Ref, State: paykoi.OperationSucceeded}, nil
}

func (f *checkoutFixture) Refund(_ context.Context, req paykoi.RefundRequest) (paykoi.Refund, error) {
	f.refunds = append(f.refunds, req)
	return paykoi.Refund{Ref: req.Ref, State: paykoi.OperationUnknown}, nil
}

func (f *checkoutFixture) LookupRefund(_ context.Context, ref paykoi.RefundRef) (paykoi.Refund, error) {
	if len(f.refunds) == 0 || f.refunds[0].Ref != ref {
		return paykoi.Refund{}, paykoi.ErrInvalidRequest
	}
	return paykoi.Refund{Ref: ref, State: paykoi.OperationSucceeded, Amount: &f.refunds[0].Amount}, nil
}

func TestSandboxWorkflow(t *testing.T) {
	f := &checkoutFixture{}
	h := sandboxHandler(f)
	post := func(path, source string, status int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, origin+path, nil)
		r.Header.Set("Origin", source)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("POST %s got HTTP %d", path, w.Code)
		}
		return w.Body.String()
	}
	post("/pay", origin, 303)
	post("/refund", origin, 409)
	post("/refund-status", origin, 502)
	f.paid = true
	post("/refund", "https://other.example", 403)
	post("/refund", origin, 200)
	post("/refund", origin, 200)
	if f.order.OrderID == "" || len(f.refunds) != 2 || f.refunds[0].Ref.RequestID == "" ||
		f.refunds[0].Ref.Payment.OrderID != f.order.OrderID || f.refunds[0] != f.refunds[1] {
		t.Fatal("expected one stable demo refund identity")
	}
	if !strings.Contains(post("/refund-status", origin, 200), "10 分") {
		t.Error("wrong refund amount")
	}
}
