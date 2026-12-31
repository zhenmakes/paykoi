// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Run a single one-yuan sandbox checkout on the loopback interface.
// The order and its single stable refund request ID live in memory.
package main

import (
	"crypto/rand"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/zhenmakes/paykoi"
	"github.com/zhenmakes/paykoi/alipay"
)

const origin = "http://127.0.0.1:8185"

// The demo stays sandbox-only even if the host application uses production.
func sandboxConfig(getenv func(string) string) (alipay.Config, alipay.Options, error) {
	opts := alipay.Options{Environment: alipay.Sandbox, Protocol: alipay.Protocol(getenv("ALIPAY_PROTOCOL"))}
	cfg := alipay.Config{AppID: getenv("ALIPAY_APP_ID"), SellerID: getenv("ALIPAY_SELLER_ID")}
	if opts.Protocol == "" {
		opts.Protocol = alipay.V2
	}
	if env := getenv("ALIPAY_ENVIRONMENT"); env != "" && env != string(alipay.Sandbox) {
		return cfg, opts, fmt.Errorf("this example supports only the sandbox")
	}
	app, platform, root := getenv("ALIPAY_APP_CERT_FILE"), getenv("ALIPAY_PUBLIC_CERT_FILE"), getenv("ALIPAY_ROOT_CERT_FILE")
	pub := getenv("ALIPAY_PUBLIC_KEY_FILE")
	if app != "" || platform != "" || root != "" {
		if app == "" || platform == "" || root == "" || pub != "" {
			return cfg, opts, fmt.Errorf("set all three certificate files and unset ALIPAY_PUBLIC_KEY_FILE")
		}
		certs, err := alipay.LoadCertificates(app, platform, root)
		if err != nil {
			return cfg, opts, err
		}
		opts.Certificates = certs
	} else {
		key, err := os.ReadFile(pub)
		if err != nil {
			return cfg, opts, fmt.Errorf("set ALIPAY_PUBLIC_KEY_FILE to a readable sandbox key file")
		}
		cfg.AlipayPublicKey = string(key)
	}
	key, err := os.ReadFile(getenv("ALIPAY_PRIVATE_KEY_FILE"))
	if err != nil {
		return cfg, opts, fmt.Errorf("set ALIPAY_PRIVATE_KEY_FILE to a readable sandbox key file")
	}
	cfg.PrivateKey = string(key)
	return cfg, opts, nil
}

func main() {
	cfg, opts, err := sandboxConfig(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	client, err := alipay.NewWithOptions(cfg, opts)
	if err != nil {
		log.Fatal(err)
	}
	server := &http.Server{Addr: "127.0.0.1:8185", ReadHeaderTimeout: 5 * time.Second, Handler: sandboxHandler(client)}
	log.Printf("open %s in a browser (trade protocol %s)", origin, opts.Protocol)
	log.Fatal(server.ListenAndServe())
}

type sandboxClient interface {
	paykoi.Creator
	paykoi.PaymentLookup
	paykoi.Closer
	paykoi.Refunder
	paykoi.RefundLookup
}

func sandboxHandler(client sandboxClient) http.Handler {
	order := paykoi.CreateRequest{
		OrderID: rand.Text(), Subject: "PayKoi sandbox", Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY},
		ExpiresAt: time.Now().Add(15 * time.Minute),
	}
	ref := paykoi.PaymentRef{OrderID: order.OrderID}
	refund := paykoi.RefundRequest{
		Ref:            paykoi.RefundRef{Payment: ref, RequestID: rand.Text()},
		OriginalAmount: &order.Amount, Amount: paykoi.Amount{Minor: 10, Currency: paykoi.CNY},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>PayKoi</title>
<h1>支付宝沙箱 · ¥1.00</h1><form method="post" action="/pay" target="_blank" rel="noopener">
<button>打开沙箱收银台</button></form><form method="post" action="/status"><button>查单</button></form>
<form method="post" action="/close"><button>关闭未付款交易</button></form>
<p>付款后可申请一笔 0.10 元退款。重复点击沿用同一个退款请求号。</p>
<form method="post" action="/refund"><button>申请沙箱退款</button></form>
<form method="post" action="/refund-status"><button>查询本次退款</button></form></html>`)
	})
	mux.HandleFunc("POST /pay", func(w http.ResponseWriter, r *http.Request) {
		checkout, err := client.Create(r.Context(), order)
		if err != nil {
			http.Error(w, "无法发起支付，请检查配置和有效期。", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, checkout.RedirectURL, http.StatusSeeOther)
	})
	mux.HandleFunc("POST /status", func(w http.ResponseWriter, r *http.Request) {
		p, err := client.Lookup(r.Context(), ref)
		if err != nil || p.Ref.OrderID != order.OrderID || p.Amount != order.Amount {
			http.Error(w, "未能确认这笔交易，请返回后再查询。", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, "沙箱交易状态 %s（%s）", p.State, p.RawStatus)
	})
	mux.HandleFunc("POST /close", func(w http.ResponseWriter, r *http.Request) {
		result, err := client.Close(r.Context(), paykoi.CloseRequest{Ref: ref})
		if err != nil {
			http.Error(w, "未确认关单，请查单。", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, "沙箱关单结果 %s", result.State)
	})
	mux.HandleFunc("POST /refund", func(w http.ResponseWriter, r *http.Request) {
		p, err := client.Lookup(r.Context(), ref)
		if err != nil || p.State != paykoi.PaymentPaid || p.Ref.OrderID != order.OrderID || p.Amount != order.Amount {
			http.Error(w, "尚未确认原交易已付款，未发起退款。", http.StatusConflict)
			return
		}
		result, err := client.Refund(r.Context(), refund)
		if err != nil {
			http.Error(w, "未确认退款结果，请查询本次退款。", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, "沙箱退款结果 %s。请稍后查询本次退款。", result.State)
	})
	mux.HandleFunc("POST /refund-status", func(w http.ResponseWriter, r *http.Request) {
		detail, err := client.LookupRefund(r.Context(), refund.Ref)
		if err != nil || detail.State != paykoi.OperationSucceeded || detail.Amount == nil || *detail.Amount != refund.Amount {
			http.Error(w, "尚未确认本次退款金额，请稍后复查。", http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, "已确认本次退款 %d 分。", detail.Amount.Minor)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Host != "127.0.0.1:8185" || (r.Method == http.MethodPost && r.Header.Get("Origin") != origin) {
			http.Error(w, "local browser only", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
