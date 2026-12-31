// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
)

func TestBillCSVTrade(t *testing.T) {
	const tradeID = "00001234567890123456789012345678"
	const header = "商品名称,商户订单号,创建时间,支付宝交易号,业务类型,订单金额（元）,商家实收(元),服务费（元）,退款批次号/请求号,完成时间,备注"
	const data = "\ufeff#支付宝业务明细查询\r\n#商户PID：[67890]\r\n" +
		"#起始日期：[2026年12月31日 00:00:00] 终止日期：[2027年01月01日 00:00:00]\r\n" +
		"#业务明细列表\r\n" + header + ",\r\n" +
		"\"商品, \"\"A\"\"\r\n组合\",P1\t,2026-12-30 23:59:59," + tradeID + "\t,交易,\"1,234.56\",999.90,-1.25,,2026-12-31 01:02:03,\r\n" +
		"商品,P1,," + tradeID + ",退款,-20.01,-19.00,0.10,R1\t,2026/12/31 14:00:00,,\r\n" +
		"商品,P1,," + tradeID + ",退款,30.02,,0,R2,2026-12-31 15:00:00,\r\n" +
		"商品,P1,," + tradeID + ",待核对调整,-3.50,,,,,\r\n" +
		"#业务明细列表结束\r\n#交易合计：1笔\r\n合计,4笔,不作为交易\r\n"
	req := BillRequest{Type: TradeBill, Date: "2026-12-31"}
	lines, err := parseBillCSV(t.Context(), []byte(data), req, "67890", 4)
	if err != nil || len(lines) != 4 {
		t.Fatalf("trade detail: %d rows, %v", len(lines), err)
	}
	for i, want := range []struct {
		kind     paykoi.StatementKind
		amount   int64
		refundID string
	}{
		{paykoi.StatementPayment, 123456, ""}, {paykoi.StatementRefund, -2001, "R1"},
		{paykoi.StatementRefund, -3002, "R2"}, {paykoi.StatementOther, -350, ""},
	} {
		got := lines[i]
		if got.Kind != want.kind || got.RefundRequestID != want.refundID ||
			got.Ref != (paykoi.PaymentRef{OrderID: "P1", TradeID: tradeID}) ||
			got.Gross != (paykoi.Amount{Currency: paykoi.CNY, Minor: want.amount}) {
			t.Errorf("row %d: unexpected reference, classification or signed amount", i)
		}
	}
	first := lines[0]
	if first.OccurredAt == nil || *first.OccurredAt != time.Date(2026, 12, 30, 17, 2, 3, 0, time.UTC) ||
		first.Fee == nil || first.Fee.Minor != -125 || first.Received == nil || first.Received.Minor != 99990 ||
		lines[1].Received.Minor != -1900 || lines[1].Fee.Minor != 10 || lines[2].Fee == nil ||
		lines[2].Fee.Minor != 0 || lines[2].Received != nil || lines[3].RawType != "待核对调整" ||
		lines[3].OccurredAt != nil || lines[3].Fee != nil {
		t.Fatal("unexpected timestamps or optional fields")
	}
}

func TestBillCSVFund(t *testing.T) {
	const data = "#支付宝账务明细查询\n#商户号:67890\n#开始时间:2024-02-01,结束时间:2024-02-29 23:59:59\n" +
		"账务流水号,业务流水号,业务类型,入账时间,收入金额（元）,支出金额(元),账户余额（元）,商户订单号\n" +
		"00001234567890123456789012345678\t,B1,交易,2024-02-04 11:32:20,100.01,0.00,\"100,000,100.01\",P1\n" +
		"L2,B2,收费,2024-02-04 11:32:20,,0.01,\"100,000,100.00\",P1\n" +
		"L3,,提现,2024-02-05 13:00:00,0,-90,,\n" +
		"#账务明细列表结束\n#收入笔数,1,支出笔数,2\n"
	lines, err := parseBillCSV(t.Context(), []byte(data), BillRequest{Type: FundBill, Date: "2024-02"}, "67890", 3)
	if err != nil || len(lines) != 3 {
		t.Fatalf("fund detail: %d rows, %v", len(lines), err)
	}
	for i, gross := range []int64{10001, -1, -9000} {
		if lines[i].Kind != paykoi.StatementFund || lines[i].Gross.Minor != gross || lines[i].Ref.TradeID != "" {
			t.Errorf("row %d: incorrect fund direction or fabricated trade ID", i)
		}
	}
	if lines[0].LineID != "00001234567890123456789012345678" || lines[0].Balance == nil || lines[0].Balance.Minor != 10000010001 ||
		lines[0].Ref.OrderID != "P1" || lines[0].OccurredAt == nil || lines[0].OccurredAt.Format(time.RFC3339) != "2024-02-04T03:32:20Z" ||
		lines[1].RawType != "收费" || lines[2].Balance != nil {
		t.Fatal("fund reference, time or balance changed")
	}
}

func TestBillCSVFundTotals(t *testing.T) {
	req := BillRequest{Type: FundBill, Date: "2025-03"}
	for _, amounts := range []string{
		"收入金额（+元）,支出金额（-元）", "收入金额(+元),支出金额(-元)",
		"收入（+元）,支出（-元）", "收入(+元),支出(-元)", "收入（＋元）,支出（－元）",
	} {
		header := "账务流水号,业务类型," + amounts + "\n"
		const totals = "#账务明细列表结束\n#账务汇总\n收入笔数,收入金额（+元）,支出笔数,支出金额（-元）\n1,123.00,0,0\n收入合计：123.00元\n"
		for _, separator := range []string{totals + header, totals} {
			body := header + "001,交易,123.00,\n" + separator + "002,手续费,0,-1.23\n"
			lines, err := parseBillCSV(t.Context(), []byte(body), req, "67890", 2)
			if err != nil || len(lines) != 2 || lines[0].Gross.Minor != 12300 || lines[1].Gross.Minor != -123 {
				t.Errorf("%s: summary confused with later details: %d lines, %v", amounts, len(lines), err)
			}
		}
	}
}

func TestBillCSVVariants(t *testing.T) {
	req := BillRequest{Type: TradeBill, Date: "2026-12-31"}
	const header = "商家订单号,交易号,交易类型,交易金额,退款金额,退款请求号\n"
	for _, heading := range []string{"", "#商户号：[123***]\n", "#账号：[other@example.org]\n", "#商家PID：67890\n"} {
		lines, err := parseBillCSV(t.Context(), []byte(heading+header), req, "67890", 10)
		if err != nil || len(lines) != 0 {
			t.Fatalf("empty detail: %v", err)
		}
	}
	lines, err := parseBillCSV(t.Context(), []byte(header+"P1,T1,退款,100.00,0.01,R1\nP1,T1,交易,-1.00,,\n"), req, "67890", 10)
	if err != nil || len(lines) != 2 || lines[0].Gross.Minor != -1 || lines[0].RefundRequestID != "R1" ||
		lines[1].Kind != paykoi.StatementOther {
		t.Fatal("did not preserve the individual refund or ambiguous transaction")
	}
	for _, summary := range []string{"#支付宝业务明细查询(汇总)\n表头\n", "业务类型,交易笔数,订单金额（元）\n交易,2,3.00\n"} {
		if _, err := parseBillCSV(t.Context(), []byte(summary), req, "67890", 10); !errors.Is(err, errBillSummary) {
			t.Fatal("summary file was not identified")
		}
	}
}

func TestBillCSVRejectsInvalid(t *testing.T) {
	const header = "支付宝交易号,商户订单号,业务类型,订单金额（元）,服务费,完成时间\n"
	const valid = header + "T1,P1,交易,5.55,,\n"
	const fund = "账务流水号,业务类型,收入（元）,支出（元）\n"
	for _, tc := range []struct {
		kind BillType
		data string
	}{
		{TradeBill, ""}, {TradeBill, "\xff"}, {TradeBill, fund}, {FundBill, valid},
		{TradeBill, "#商户号：[12345]\n" + valid},
		{TradeBill, "#商户PID:12345\n" + valid},
		{TradeBill, "#起始日期:2026-12-02\n" + valid},
		{TradeBill, "#结束时间:2027-01-01 12:00:00\n" + valid},
		{TradeBill, "商户订单号,业务类型,订单金额,订单金额（元）\n"},
		{TradeBill, valid + "T2,P2,交易,1.00\n"},
		{TradeBill, valid + "T2,P2,交易,,,\n"},
		{TradeBill, valid + "T2,P2,交易,1.00,private,\n"},
		{TradeBill, valid + "T2,P2,交易,1.00,,private\n"},
		{TradeBill, valid + "T2,P2,交易,\"private\n"},
		{TradeBill, valid + "T2,P2,交易,1.00,,\nT3,P3,交易,1.00,,\n"},
		{FundBill, fund + "L1,交易,10,1\n"},
		{FundBill, fund + "L1,交易,,\n"},
		{FundBill, fund + ",交易,5.0,0\n"},
		{FundBill, fund + "L1,交易,-10,0\n"},
	} {
		req := BillRequest{Type: tc.kind, Date: "2026-12-31"}
		got, err := parseBillCSV(t.Context(), []byte(tc.data), req, "67890", 2)
		if !errors.Is(err, paykoi.ErrInvalidResponse) || got != nil || strings.Contains(err.Error(), "private") {
			t.Errorf("expected a redacted error without partial results for %q, got %v", tc.data, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := parseBillCSV(ctx, []byte(valid), BillRequest{Type: TradeBill}, "67890", 10); !errors.Is(err, context.Canceled) {
		t.Error("ignored cancellation")
	}
}

func TestBillCSVBoundaryAndMarkers(t *testing.T) {
	const header = "商品名称,商户订单号,业务类型,订单金额\n"
	req := BillRequest{Type: TradeBill, Date: "2024-02"}
	for _, dates := range []string{"#起始日期:2024-02-01,结束时间:2024-02-29 23:59:59\n", "#开始时间:2024年2月1日 00:00:00,终止时间:2024年3月1日 00:00:00\n"} {
		rows, err := parseBillCSV(t.Context(), []byte(dates+header+"#新品,P1,交易,1.00\n合计,P2,交易,2.00\n"), req, "67890", 2)
		if err != nil || len(rows) != 2 {
			t.Fatalf("detail rows misclassified: %d, %v", len(rows), err)
		}
	}
	for _, data := range []string{"#开始日期:2024-02-02\n" + header, "#结束时间:2024-02-28\n" + header,
		header + strings.Repeat("a", 256<<10) + ",P1,交易,1.00\n", header + strings.Repeat(",", 512) + "\n",
		header + "#新品,P1,交易,invalid\n"} {
		if rows, err := parseBillCSV(t.Context(), []byte(data), req, "67890", 2); rows != nil || !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Error("accepted incorrect period or invalid row")
		}
	}
}

func TestBillMoney(t *testing.T) {
	for value, fen := range map[string]int64{
		"0": 0, "1.2": 120, "-0.02": -2, "+3": 300, "9,000.65": 900065,
		"92233720368547758.07": 1<<63 - 1, "-92233720368547758.08": -1 << 63,
	} {
		got, err := billMoney(value)
		if err != nil || got == nil || got.Minor != fen || got.Currency != paykoi.CNY {
			t.Errorf("billMoney(%q) = %+v, %v", value, got, err)
		}
	}
	for _, value := range []string{"12,34", "1,2,000", "-", "1e3", "NaN", "1.", "1.001", "1.0,0", "92233720368547758.08", "-92233720368547758.09"} {
		if _, err := billMoney(value); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Errorf("accepted amount %q", value)
		}
	}
}
