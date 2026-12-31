// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

// Run with go run ./examples/alipaybill. No network access or keys are needed.
package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/zhenmakes/paykoi"
	"github.com/zhenmakes/paykoi/alipay"
)

const sample = `支付宝交易号,商户订单号,业务类型,订单金额（元）,退款批次号/请求号
T1,P1,交易,10.00,
T1,P1,退款,-2.00,R1
T1,P1,退款,-1.50,R2
T2,P2,交易,4.00,
`

func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, w io.Writer) error {
	account := paykoi.AccountRef{Provider: "alipay", Environment: "sandbox", AppID: "12345", MerchantID: "67890"}
	// In a connected application, client.DownloadBill(ctx, req) supplies
	// the same Statement directly from an authenticated gateway response.
	file := alipay.BillFile{
		Account: account,
		Request: alipay.BillRequest{Type: alipay.TradeBill, Date: "2025-01-02"},
		Data:    []byte(sample),
	}
	statement, err := file.Parse(ctx)
	if err != nil {
		return err
	}

	// Select successful local movements independently for the same period.
	// R2 was recorded at 1.00 locally. P2 has no local record.
	order := paykoi.PaymentRef{OrderID: "P1", TradeID: "T1"}
	local := paykoi.Statement{
		Account: account, Type: paykoi.TradeStatement, Period: "2025-01-02",
		Lines: []paykoi.StatementLine{
			{Kind: paykoi.StatementPayment, Ref: order, Gross: paykoi.Amount{Minor: 1000, Currency: paykoi.CNY}},
			{Kind: paykoi.StatementRefund, Ref: order, RefundRequestID: "R1", Gross: paykoi.Amount{Minor: -200, Currency: paykoi.CNY}},
			{Kind: paykoi.StatementRefund, Ref: order, RefundRequestID: "R2", Gross: paykoi.Amount{Minor: -100, Currency: paykoi.CNY}},
		},
	}
	report, err := paykoi.Reconcile(statement, local)
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(w, "已匹配 %d 笔，差异 %d 组\n", report.Matched, len(report.Differences)); err != nil {
		return err
	}
	for _, d := range report.Differences {
		if _, err = fmt.Fprintf(w, "%s  账单索引 %v  本地索引 %v\n", d.Reason, d.StatementRows, d.LocalRows); err != nil {
			return err
		}
	}
	return nil
}
