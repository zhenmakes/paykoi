// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zhenmakes/paykoi"
	"golang.org/x/text/encoding/simplifiedchinese"
)

const (
	detailHeader  = "支付宝交易号,商户订单号,业务类型,订单金额（元）,退款批次号/请求号,完成时间\r\n"
	detailPayment = "T1,P1,交易,10.00,,2025-01-02 13:43:22\r\n"
	detailRefund  = "T1,P1,退款,-2.00,R1,2025-01-02 13:45:00\r\n"
)

func offlineBill(data []byte) BillFile {
	return BillFile{Account: paykoi.AccountRef{Provider: "alipay", Environment: "sandbox", MerchantID: "67890", AppID: "12345"},
		Request: BillRequest{Type: TradeBill, Date: "2025-01-02"}, Data: data}
}

func TestBillPeriods(t *testing.T) {
	// The period changes in UTC+8 while UTC is still in February.
	now := time.Date(2026, 2, 28, 16, 0, 0, 0, time.UTC)
	for _, valid := range []string{"2026-02-28", "2026-02", "2024-02-29", "2020-03", "2020-03-01"} {
		if err := (BillRequest{Date: valid, Type: FundBill}).validate(now); err != nil {
			t.Errorf("rejected %s: %v", valid, err)
		}
	}
	for _, invalid := range []string{"2026-03", "2026-03-01", "2026-04", "2026-02-29", "2020-02-29", "2020-02", "2026-1-1", "2026-01 ", "2026-00", "0000-01", ""} {
		if err := (BillRequest{Date: invalid, Type: TradeBill}).validate(now); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Errorf("accepted %s", invalid)
		}
	}
	c, _ := operationClient(t)
	if _, err := c.DownloadBill(t.Context(), BillRequest{Type: "other", Date: "2025-02"}); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("accepted unknown type")
	}
	file := offlineBill([]byte(detailHeader))
	file.Request.Date = "2016-01"
	if _, err := file.Parse(t.Context()); err != nil {
		t.Fatal("offline archive affected by gateway retention window")
	}
}

type billPart struct{ name, body string }

func billArchive(t *testing.T, parts ...billPart) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, part := range parts {
		f, err := z.CreateHeader(&zip.FileHeader{Name: part.name, NonUTF8: true, Method: zip.Deflate})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, part.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestBillArchiveToLedger(t *testing.T) {
	gbk := func(s string) string {
		t.Helper()
		data, err := simplifiedchinese.GBK.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	file := offlineBill(billArchive(t,
		billPart{gbk("业务明细(汇总).csv"), gbk(detailHeader + detailPayment)},
		billPart{"readme.txt", "ignore"},
		billPart{"part1/业务明细.CSV", "\ufeff" + detailHeader + detailPayment},
		billPart{gbk("账单_2.csv"), gbk(detailHeader + detailRefund)},
		billPart{"report.csv", "#交易汇总\n交易笔数,总金额\n2,8.00\n"},
	))
	statement, err := file.Parse(t.Context())
	if err != nil || len(statement.Lines) != 2 {
		t.Fatalf("split file: %v, rows %d", err, len(statement.Lines))
	}
	local := paykoi.Statement{Type: paykoi.TradeStatement, Account: file.Account, Period: "2025-01-02", Lines: []paykoi.StatementLine{
		{Kind: paykoi.StatementRefund, Ref: paykoi.PaymentRef{OrderID: "P1"}, RefundRequestID: "R1", Gross: paykoi.Amount{Minor: -200, Currency: paykoi.CNY}},
		{Kind: paykoi.StatementPayment, Ref: paykoi.PaymentRef{OrderID: "P1"}, Gross: paykoi.Amount{Minor: 1000, Currency: paykoi.CNY}},
	}}
	if got, err := paykoi.Reconcile(statement, local); err != nil || got.Matched != 2 || len(got.Differences) != 0 {
		t.Fatalf("reconcile = %+v, %v", got, err)
	}
	file.FileCode = EmptyBillFile
	if s, err := file.Parse(t.Context()); !errors.Is(err, paykoi.ErrInvalidResponse) || len(s.Lines) > 0 {
		t.Fatal("accepted contradictory empty marker")
	}
	file.Data = []byte(detailHeader)
	if s, err := file.Parse(t.Context()); err != nil || len(s.Lines) != 0 || s.Account != file.Account {
		t.Fatal("failed to parse genuine empty bill")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := file.Parse(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	file.Account.Environment = ""
	if _, err := file.Parse(t.Context()); !errors.Is(err, paykoi.ErrInvalidRequest) {
		t.Fatal("missing account accepted")
	}
	file = offlineBill([]byte("private-buyer"))
	js, err := json.Marshal(file)
	if err != nil || strings.Contains(string(js)+fmt.Sprintf("%+v %#v", file, file), "private-buyer") || bytes.Contains(js, []byte("Data")) {
		t.Fatal("raw bill exposed in formatting")
	}
}

func TestBillArchiveFailsClosed(t *testing.T) {
	ok := billPart{"first.csv", detailHeader + detailPayment}
	many := make([]billPart, maxBillEntries+1)
	for i := range many {
		many[i] = billPart{fmt.Sprintf("%d.csv", i), detailHeader}
	}
	large := billArchive(t, ok)
	central := bytes.Index(large, []byte("PK\x01\x02"))
	if central < 0 {
		t.Fatal("missing test ZIP central directory")
	}
	binary.LittleEndian.PutUint32(large[central+24:], maxBillExpanded+1)
	corrupt := billArchive(t, ok)
	corrupt[bytes.Index(corrupt, []byte("PK\x01\x02"))+16] ^= 1
	for name, data := range map[string][]byte{
		"unreadable": {0xff}, "empty": nil, "not a bill": []byte("<html>error</html>"),
		"corrupt": corrupt, "oversized": large, "truncated": []byte("PK\x03\x04"),
		"entries":      billArchive(t, many...),
		"summary only": billArchive(t, billPart{"业务汇总.csv", detailHeader}),
		"partial":      billArchive(t, ok, billPart{"next.csv", detailHeader + "private-buyer"}),
		"duplicate":    billArchive(t, ok, ok),
		"path":         billArchive(t, ok, billPart{"../second.csv", detailHeader}),
		"merchant":     billArchive(t, ok, billPart{"other.csv", "#商户号:11111\n" + detailHeader}),
	} {
		t.Run(name, func(t *testing.T) {
			s, err := offlineBill(data).Parse(t.Context())
			if !errors.Is(err, paykoi.ErrInvalidResponse) || s.Lines != nil || strings.Contains(err.Error(), "private-buyer") {
				t.Fatalf("expected atomic rejection: %v", err)
			}
		})
	}
}

func TestBillDownloadLimits(t *testing.T) {
	c, _, _ := testClient(t)
	const base = "https://dwbillcenter.alipay.com/downloadBillFile.resource?"
	c.httpClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected request"); return nil, nil })
	for _, u := range []string{base, base + "pid=678900156", base + "userId=678900157", base + "pid=11111", base + "userId=67890&userId=11111", base + "token=private#fragment", base + "token=%xx", strings.Replace(base, "File.", "FileX.", 1) + "token=private"} {
		if _, err := c.fetchBill(t.Context(), u); !errors.Is(err, paykoi.ErrInvalidResponse) {
			t.Fatal("accepted invalid URL")
		}
	}
	c.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(detailHeader))}, nil
	})
	if _, err := c.fetchBill(t.Context(), base+"userId=678900156"); err != nil {
		t.Fatal("legacy bill userId rejected")
	}
	for _, length := range []int64{maxBillBytes + 1, 100, -1} {
		c.httpClient.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			data := "short"
			if length == -1 {
				data = ""
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), ContentLength: length}, nil
		})
		if data, err := c.fetchBill(t.Context(), base+"pid=67890"); !errors.Is(err, paykoi.ErrInvalidResponse) || len(data) > 0 {
			t.Fatal("oversized, empty or truncated bill accepted")
		}
	}
}
