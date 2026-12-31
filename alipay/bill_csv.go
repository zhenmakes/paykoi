// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipay

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhenmakes/paykoi"
)

var (
	errBillSummary     = errors.New("alipay: statement summary")
	billPID            = regexp.MustCompile(`(?i)(?:商户|商家)(?:号|[ ]*PID)[\s:：,，\[【]*([0-9]+)(?:[\s,，\]】]|$)`)
	billDate           = regexp.MustCompile(`(起始|开始|终止|结束)(?:日期|时间)[\s:：,，\[【]*([0-9]{4}[-年/][0-9]{1,2}[-月/][0-9]{1,2})日?(?:\s+([0-9:]+))?`)
	billDecimal        = regexp.MustCompile(`^[+-]?(?:[0-9]+|[0-9]{1,3}(?:,[0-9]{3})+)(?:\.[0-9]{1,2})?$`)
	billUnit           = regexp.MustCompile(`[（(][+＋\-－]?元[）)]$`)
	billTotals         = regexp.MustCompile(`^(?:(?:交易|退款|收款|收入|支出)?(?:合计|总计|小计|汇总|统计)(?:[：:\s]|$)|共\s*[0-9]+\s*笔)`)
	billDateSeparators = strings.NewReplacer("年", "-", "月", "-", "日", "", "/", "-")
)

// parseBillCSV accepts a single already-decoded detail file. A failure never
// returns partial rows or echoes file contents (which can include buyer data).
func parseBillCSV(ctx context.Context, data []byte, req BillRequest, sellerID string, maxRows int) ([]paykoi.StatementLine, error) {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, paykoi.ErrInvalidResponse
	}
	// Bound individual records too. A single row of delimiters could
	// otherwise allocate millions of field indexes before width validation.
	const maxRecord = 256 << 10
	source := bytes.NewReader(bytes.TrimPrefix(data, []byte("\uFEFF")))
	bounded := &io.LimitedReader{R: source}
	r := csv.NewReader(bounded)
	r.FieldsPerRecord, r.TrimLeadingSpace, r.ReuseRecord = -1, true, true
	var header billHeader
	var lines []paykoi.StatementLine
	var summary, footer bool
	var totals []string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		before := r.InputOffset()
		// csv.Reader can buffer data past the last record boundary.
		buffered := source.Size() - int64(source.Len()) - before
		bounded.N = maxRecord + 1 - buffered
		row, err := r.Read()
		if r.InputOffset()-before > maxRecord || len(row) > 512 {
			return nil, fmt.Errorf("%w: oversized statement record", paykoi.ErrInvalidResponse)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: malformed statement CSV", paykoi.ErrInvalidResponse)
		}
		blank := true
		for i := range row {
			row[i] = strings.TrimSpace(row[i])
			blank = blank && row[i] == ""
		}
		if blank {
			continue
		}
		// Alipay exports can include an extra comma after the last field.
		for len(row) > 0 && row[len(row)-1] == "" && len(row) > header.width {
			row = row[:len(row)-1]
		}
		// A product name or note in column zero can literally start with
		// '#' or '合计'. Data in an independent ID column takes priority.
		marker := strings.HasPrefix(row[0], "#") || billTotals.MatchString(row[0])
		if marker && header.hasDetailID(row) {
			marker = false
		}
		comment := marker && strings.HasPrefix(row[0], "#")
		if comment {
			row[0] = strings.TrimSpace(strings.TrimPrefix(row[0], "#"))
			if strings.Contains(row[0], "明细列表结束") || strings.Contains(row[0], "汇总") {
				footer = true
			}
		}
		if header.width == 0 || footer {
			text := strings.Join(row, ",")
			if err := checkBillMetadata(text, req.Date, sellerID); err != nil {
				return nil, err
			}
			next, err := readBillHeader(row, req.Type)
			if err != nil {
				return nil, err
			}
			if next.width != 0 {
				header, footer, totals = next, false, nil
				continue
			}
			// Summary tables can follow a detail end marker. Keep scanning
			// instead of silently discarding a later block of transactions.
			if strings.Contains(text, "笔数") {
				totals = slices.Clone(row)
				summary = true
				continue
			}
			if header.width == 0 {
				summary = summary || strings.Contains(text, "汇总") || billTotals.MatchString(row[0])
				continue
			}
			if billCountRow(row, totals) {
				continue
			}
		}
		if marker {
			continue
		}
		if len(row) != header.width || len(lines) >= maxRows {
			return nil, fmt.Errorf("%w: invalid statement width or row limit exceeded", paykoi.ErrInvalidResponse)
		}
		line, err := header.line(row, req.Type)
		if err != nil {
			n, _ := r.FieldPos(0)
			return nil, fmt.Errorf("%w: invalid statement at line %d", paykoi.ErrInvalidResponse, n)
		}
		lines = append(lines, line)
		footer, totals = false, nil
	}
	if header.width == 0 {
		if summary {
			return nil, errBillSummary
		}
		return nil, fmt.Errorf("%w: missing statement header", paykoi.ErrInvalidResponse)
	}
	return lines, nil
}

func billCountRow(row, totals []string) bool {
	if len(row) != len(totals) {
		return false
	}
	for i, name := range totals {
		if strings.Contains(name, "笔数") {
			if _, err := strconv.ParseUint(row[i], 10, 64); err != nil {
				return false
			}
		} else if !strings.Contains(name, "类型") && row[i] != "" && !billDecimal.MatchString(row[i]) {
			return false
		}
	}
	return true
}

// Only explicit numeric merchant IDs are authoritative. The generic account
// heading can be a masked email address, phone number, or other login.
func checkBillMetadata(text, date, sellerID string) error {
	for _, m := range billPID.FindAllStringSubmatch(text, -1) {
		if sellerID != "" && m[1] != sellerID {
			return fmt.Errorf("%w: statement merchant mismatch", paykoi.ErrInvalidResponse)
		}
	}
	for _, m := range billDate.FindAllStringSubmatch(text, -1) {
		day, err := time.Parse("2006-1-2", billDateSeparators.Replace(m[2]))
		if err != nil {
			return paykoi.ErrInvalidResponse
		}
		// A daily extract cannot stand in for an entire month.
		first := date
		if len(date) == 7 {
			first += "-01"
		}
		start, err := time.Parse(time.DateOnly, first)
		if err != nil {
			return paykoi.ErrInvalidResponse
		}
		boundary := start.AddDate(0, 0, 1)
		if len(date) == 7 {
			boundary = start.AddDate(0, 1, 0)
		}
		expected := start
		if m[1] == "终止" || m[1] == "结束" {
			// An ending boundary may be inclusive or midnight of the next day.
			if day.Equal(boundary) && (m[3] == "" || m[3] == "00:00:00" || m[3] == "00:00") {
				continue
			}
			expected = boundary.AddDate(0, 0, -1)
		}
		if !day.Equal(expected) {
			return fmt.Errorf("%w: statement date mismatch", paykoi.ErrInvalidResponse)
		}
	}
	return nil
}

type billHeader struct {
	width   int
	columns map[string]int
}

func (h billHeader) hasDetailID(row []string) bool {
	if len(row) != h.width {
		return false
	}
	for _, name := range []string{"支付宝交易号", "交易号", "商户订单号", "商家订单号", "账务流水号"} {
		if i := h.columns[name]; i > 0 && row[i] != "" {
			return true
		}
	}
	return false
}

func readBillHeader(row []string, kind BillType) (billHeader, error) {
	h := billHeader{width: len(row), columns: make(map[string]int)}
	duplicate := false
	for i, name := range row {
		name = strings.TrimSpace(billUnit.ReplaceAllString(strings.ReplaceAll(name, "帐", "账"), ""))
		if _, exists := h.columns[name]; exists && name != "" {
			duplicate = true
		}
		h.columns[name] = i
	}
	has := func(name string) bool { _, ok := h.columns[name]; return ok }
	trade := (has("支付宝交易号") || has("交易号") || has("商户订单号") || has("商家订单号")) &&
		(has("业务类型") || has("交易类型")) && (has("订单金额") || has("交易金额"))
	fund := has("账务流水号") && (has("收入") || has("收入金额")) && (has("支出") || has("支出金额"))
	if !fund && !trade {
		return billHeader{}, nil
	}
	if (kind == FundBill && !fund) || (kind == TradeBill && !trade) {
		return billHeader{}, fmt.Errorf("%w: statement type mismatch", paykoi.ErrInvalidResponse)
	}
	if duplicate {
		return billHeader{}, fmt.Errorf("%w: duplicate statement column", paykoi.ErrInvalidResponse)
	}
	return h, nil
}

func (h billHeader) line(row []string, kind BillType) (paykoi.StatementLine, error) {
	get := func(names ...string) string {
		for _, name := range names {
			if i, ok := h.columns[name]; ok && row[i] != "" {
				return row[i]
			}
		}
		return ""
	}
	line := paykoi.StatementLine{
		Kind:            paykoi.StatementOther,
		RawType:         get("业务类型", "交易类型", "账务类型"),
		Ref:             paykoi.PaymentRef{OrderID: get("商户订单号", "商家订单号"), TradeID: get("支付宝交易号", "交易号")},
		RefundRequestID: get("退款批次号/请求号", "退款批次号/退款请求号", "退款请求号", "商户退款单号", "退款批次号"),
	}
	if currency := get("币种", "交易币种"); currency != "" && currency != paykoi.CNY && currency != "人民币" {
		return line, paykoi.ErrInvalidResponse
	}
	stamp := get("完成时间", "交易完成时间", "交易时间", "支付时间", "创建时间")
	var gross int64
	if kind == FundBill {
		line.Kind, line.LineID = paykoi.StatementFund, get("账务流水号")
		stamp = get("入账时间", "记账时间", "发生时间", "账务时间", "交易时间")
		in, err := billMoney(get("收入", "收入金额"))
		if err != nil {
			return line, err
		}
		out, err := billMoney(get("支出", "支出金额"))
		if err != nil || line.LineID == "" || (in == nil && out == nil) {
			return line, paykoi.ErrInvalidResponse
		}
		if in != nil {
			gross = in.Minor
		}
		if gross < 0 || (gross != 0 && out != nil && out.Minor != 0) {
			return line, paykoi.ErrInvalidResponse
		}
		if out != nil && out.Minor != 0 {
			gross = out.Minor
			if gross > 0 {
				gross = -gross
			}
		}
	} else {
		value := get("订单金额", "交易金额")
		if line.RawType == "退款" && get("退款金额") != "" {
			value = get("退款金额")
		}
		amount, err := billMoney(value)
		if err != nil || amount == nil || (line.Ref.TradeID == "" && line.Ref.OrderID == "") {
			return line, paykoi.ErrInvalidResponse
		}
		gross = amount.Minor
		switch line.RawType {
		case "交易", "支付", "收款":
			if gross > 0 && line.RefundRequestID == "" {
				line.Kind = paykoi.StatementPayment
			}
		case "退款":
			if gross != 0 {
				line.Kind = paykoi.StatementRefund
				if gross > 0 {
					gross = -gross
				}
			}
		}
	}
	line.Gross = paykoi.Amount{Minor: gross, Currency: paykoi.CNY}
	var err error
	if line.Received, err = billMoney(get("商家实收", "商户实收", "商家实收金额")); err != nil {
		return line, err
	}
	if line.Fee, err = billMoney(get("服务费", "手续费")); err != nil {
		return line, err
	}
	if line.Balance, err = billMoney(get("账户余额", "账号余额", "余额")); err != nil {
		return line, err
	}
	if stamp != "" {
		when, err := time.ParseInLocation("2006-1-2 15:04:05", billDateSeparators.Replace(stamp), chinaTime)
		if err != nil {
			return line, paykoi.ErrInvalidResponse
		}
		utc := when.UTC()
		line.OccurredAt = &utc
	}
	return line, nil
}

// Balances can exceed a single payment's limit. Validate grouping before
// removing separators, then convert the signed decimal directly to fen.
func billMoney(s string) (*paykoi.Amount, error) {
	if s == "" {
		return nil, nil
	}
	if !billDecimal.MatchString(s) {
		return nil, paykoi.ErrInvalidResponse
	}
	whole, fraction, _ := strings.Cut(s, ".")
	fen, err := strconv.ParseInt(strings.ReplaceAll(whole, ",", "")+(fraction + "00")[:2], 10, 64)
	if err != nil {
		return nil, paykoi.ErrInvalidResponse
	}
	return &paykoi.Amount{Minor: fen, Currency: paykoi.CNY}, nil
}
