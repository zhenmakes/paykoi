// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Run a single one-yuan sandbox checkout on the loopback interface.
// This example keeps its order in memory and uses active queries only.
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

func key(name string) string {
	data, err := os.ReadFile(os.Getenv(name))
	if err != nil {
		log.Fatalf("set %s to a readable sandbox key file", name)
	}
	return string(data)
}

func main() {
	client, err := alipay.New(alipay.Config{
		AppID: os.Getenv("ALIPAY_APP_ID"), SellerID: os.Getenv("ALIPAY_SELLER_ID"),
		PrivateKey: key("ALIPAY_PRIVATE_KEY_FILE"), AlipayPublicKey: key("ALIPAY_PUBLIC_KEY_FILE"),
	})
	if err != nil {
		log.Fatal(err)
	}
	order := paykoi.CreateRequest{
		OrderID: rand.Text(), Subject: "PayKoi sandbox", Amount: paykoi.Amount{Minor: 100, Currency: paykoi.CNY},
		ExpiresAt: time.Now().Add(15 * time.Minute),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><title>PayKoi</title>
<h1>支付宝沙箱 · ¥1.00</h1><form method="post" action="/pay" target="_blank" rel="noopener">
<button>打开沙箱收银台</button></form><form method="post" action="/status"><button>查询本次支付</button></form></html>`)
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
		p, err := client.Query(r.Context(), order.OrderID)
		if err != nil || p.OrderID != order.OrderID || p.Amount != order.Amount {
			http.Error(w, "未能确认这笔交易，请返回后再查询。", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprintf(w, "沙箱交易状态 %s", p.Status)
	})
	server := &http.Server{Addr: "127.0.0.1:8185", ReadHeaderTimeout: 5 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			if r.Host != "127.0.0.1:8185" || (r.Method == http.MethodPost && r.Header.Get("Origin") != origin) {
				http.Error(w, "local browser only", http.StatusForbidden)
				return
			}
			mux.ServeHTTP(w, r)
		}),
	}
	log.Printf("open %s in a browser", origin)
	log.Fatal(server.ListenAndServe())
}
