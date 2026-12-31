// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import (
	"errors"
	"reflect"
	"testing"
)

func ledger(lines ...StatementLine) Statement {
	return Statement{
		Account: AccountRef{Provider: "alipay", Environment: "sandbox", MerchantID: "67890", AppID: "12345"},
		Type:    TradeStatement, Period: "2025-01-02", Lines: lines,
	}
}

func movement(order, trade, refund string, amount int64) StatementLine {
	l := StatementLine{Kind: StatementPayment, Ref: PaymentRef{OrderID: order, TradeID: trade}, RefundRequestID: refund, Gross: Amount{amount, CNY}}
	if refund != "" {
		l.Kind = StatementRefund
	}
	return l
}

func TestReconcileTrades(t *testing.T) {
	pay := movement("P", "T", "", 100)
	r1, r2 := movement("P", "T", "R1", -20), movement("P", "T", "R2", -20)
	unknown := movement("P", "T", "", -10)
	unknown.Kind = StatementRefund // No request ID: never guess by amount or order.
	bill := ledger(pay, r1, r2, unknown, movement("X", "X1", "", 1), movement("Z", "Z1", "", 20))
	local := ledger(r2, movement("P", "", "R1", -30), movement("", "T", "", 100), movement("Y", "Y1", "", 1), movement("Z", "Z2", "", 20))
	before := append([]StatementLine(nil), local.Lines...)
	got, err := Reconcile(bill, local)
	want := Reconciliation{Matched: 2, Differences: []Difference{
		{AmountMismatch, []int{1}, []int{1}},
		{UnresolvedEntry, []int{3}, nil},
		{MissingLocal, []int{4}, nil},
		{ReferenceMismatch, []int{5}, []int{4}},
		{MissingStatement, nil, []int{3}},
	}}
	if err != nil || !reflect.DeepEqual(got, want) || !reflect.DeepEqual(before, local.Lines) {
		t.Fatalf("result = %#v, %v", got, err)
	}
}

func TestReconcileNeverPicksDuplicateOrUnknown(t *testing.T) {
	a, b := movement("A", "T", "", 100), movement("B", "T", "", 100)
	c, d := movement("B", "U", "", 100), movement("B", "U", "", 100)
	unknown := StatementLine{Kind: StatementOther}
	got, err := Reconcile(ledger(a, c, unknown), ledger(b, d, unknown))
	want := Reconciliation{Differences: []Difference{
		{DuplicateEntry, []int{0, 1}, []int{0, 1}},
		{UnresolvedEntry, []int{2}, nil}, {UnresolvedEntry, nil, []int{2}},
	}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ambiguous rows = %#v, %v", got, err)
	}
	for _, lines := range [][2][]StatementLine{{{a, a}, {a}}, {{a}, {a, a}}, {{}, {a, a}}, {{a, a}, {}}} {
		got, err := Reconcile(ledger(lines[0]...), ledger(lines[1]...))
		if err != nil || got.Matched != 0 || len(got.Differences) != 1 || got.Differences[0].Reason != DuplicateEntry {
			t.Fatalf("duplicate = %#v, %v", got, err)
		}
	}
}

func TestReconcileScope(t *testing.T) {
	base := ledger()
	for _, mutate := range []func(*Statement){
		func(s *Statement) { s.Account.MerchantID = "98765" },
		func(s *Statement) { s.Account.Environment = "production" },
		func(s *Statement) { s.Account.AppID = "12346" },
		func(s *Statement) { s.Account.AuthorizedAppID = "22222" },
		func(s *Statement) { s.Period = "2025-01-03" },
		func(s *Statement) { s.Type = FundStatement },
	} {
		other := base
		mutate(&other)
		if _, err := Reconcile(base, other); !errors.Is(err, ErrInvalidRequest) {
			t.Error("accepted unrelated statements")
		}
	}
	base.Period = "2025-02-29"
	if _, err := Reconcile(base, base); !errors.Is(err, ErrInvalidRequest) {
		t.Error("invalid period")
	}
	base.Period = "2025-02"
	if got, err := Reconcile(base, base); err != nil || len(got.Differences) > 0 || got.Matched != 0 {
		t.Fatal("valid empty month")
	}
}

func TestReconcileFundAndOptionalMeasurements(t *testing.T) {
	entry := StatementLine{Kind: StatementFund, LineID: "F1", Gross: Amount{-7, CNY}, Balance: &Amount{99, CNY}}
	bill := ledger(entry)
	bill.Type = FundStatement
	for _, test := range []struct {
		change func(*StatementLine)
		reason DifferenceReason
	}{
		{func(l *StatementLine) { l.Balance = nil }, ""},
		{func(l *StatementLine) { l.Balance = &Amount{100, CNY} }, AmountMismatch},
		{func(l *StatementLine) { l.Received = &Amount{0, CNY} }, AmountMismatch},
		{func(l *StatementLine) { l.Fee = &Amount{-1, CNY} }, AmountMismatch},
		{func(l *StatementLine) { l.Gross.Currency = "USD" }, AmountMismatch},
		{func(l *StatementLine) { l.Gross.Minor = 7 }, AmountMismatch},
	} {
		local := bill
		local.Lines = []StatementLine{entry}
		test.change(&local.Lines[0])
		got, err := Reconcile(bill, local)
		if err != nil || (test.reason == "" && got.Matched != 1) || (test.reason != "" && (len(got.Differences) != 1 || got.Differences[0].Reason != test.reason)) {
			t.Fatalf("fund comparison = %#v, %v", got, err)
		}
	}
	missing := bill
	missing.Lines = []StatementLine{{Kind: StatementFund, Gross: entry.Gross}}
	got, err := Reconcile(bill, missing)
	if err != nil || len(got.Differences) != 2 || got.Differences[1].Reason != UnresolvedEntry {
		t.Fatalf("missing ledger ID = %#v, %v", got, err)
	}
}
