// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import (
	"fmt"
	"time"
)

// DifferenceReason identifies why a group could not be reconciled.
type DifferenceReason string

const (
	MissingLocal      DifferenceReason = "missing_local"
	MissingStatement  DifferenceReason = "missing_statement"
	DuplicateEntry    DifferenceReason = "duplicate"
	ReferenceMismatch DifferenceReason = "reference_mismatch"
	AmountMismatch    DifferenceReason = "amount_mismatch"
	UnresolvedEntry   DifferenceReason = "unresolved"
)

// Difference refers to zero-based indexes into the original statement and
// local ledger. All rows involved in an ambiguous match stay together.
type Difference struct {
	Reason                   DifferenceReason
	StatementRows, LocalRows []int
}

// Reconciliation contains no raw transaction values. Matched counts
// one-to-one matches. Each other input row belongs to exactly one difference.
type Reconciliation struct {
	Matched     int
	Differences []Difference
}

type entryKey struct {
	kind              StatementKind
	field, id, refund string
}

// Reconcile compares an external statement with an independently sourced
// local ledger. Both must describe the same account, kind and period.
// It does not change balances, settle orders or initiate network requests.
func Reconcile(statement, local Statement) (Reconciliation, error) {
	a := statement.Account
	if a != local.Account || a.Provider == "" || a.Environment == "" || a.MerchantID == "" ||
		statement.Type != local.Type || (statement.Type != TradeStatement && statement.Type != FundStatement) ||
		statement.Period != local.Period || !statementPeriod(statement.Period) {
		return Reconciliation{}, fmt.Errorf("%w: incompatible statement scope", ErrInvalidRequest)
	}

	// A payment may have both an order number and a trade number. Link
	// matching identifiers before comparing pairs so a duplicate on either
	// side cannot silently win based on input order. Refunds are scoped to
	// the original payment AND the individual refund request.
	n := len(statement.Lines) + len(local.Lines)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	root := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	keys := make(map[entryKey]int, n)
	link := func(i int, key entryKey) {
		if key.id == "" {
			return
		}
		if first, ok := keys[key]; ok {
			parent[root(i)] = root(first)
		} else {
			keys[key] = i
		}
	}
	for i := range n {
		line := lineAt(statement.Lines, local.Lines, i)
		if !identifiable(statement.Type, line) {
			continue
		}
		if line.Kind == StatementFund {
			link(i, entryKey{kind: line.Kind, id: line.LineID})
		} else {
			link(i, entryKey{line.Kind, "order", line.Ref.OrderID, line.RefundRequestID})
			link(i, entryKey{line.Kind, "trade", line.Ref.TradeID, line.RefundRequestID})
		}
	}
	groups := make([]Difference, 0)
	index := make(map[int]int, n)
	for i := range n {
		r := root(i)
		pos, exists := index[r]
		if !exists {
			pos = len(groups)
			index[r] = pos
			groups = append(groups, Difference{})
		}
		g := &groups[pos]
		if i < len(statement.Lines) {
			g.StatementRows = append(g.StatementRows, i)
		} else {
			g.LocalRows = append(g.LocalRows, i-len(statement.Lines))
		}
	}
	var report Reconciliation
	for _, g := range groups {
		g.Reason = compareGroup(g, statement, local)
		if g.Reason == "" {
			report.Matched++
		} else {
			report.Differences = append(report.Differences, g)
		}
	}
	return report, nil
}

func statementPeriod(period string) bool {
	layout := time.DateOnly
	if len(period) == 7 {
		layout = "2006-01"
	}
	d, err := time.Parse(layout, period)
	return err == nil && d.Year() != 0 && d.Format(layout) == period
}

func lineAt(statement, local []StatementLine, i int) StatementLine {
	if i < len(statement) {
		return statement[i]
	}
	return local[i-len(statement)]
}

func identifiable(kind StatementType, line StatementLine) bool {
	if kind == FundStatement {
		return line.Kind == StatementFund && line.LineID != ""
	}
	if line.Ref.OrderID == "" && line.Ref.TradeID == "" {
		return false
	}
	switch line.Kind {
	case StatementPayment:
		return line.RefundRequestID == ""
	case StatementRefund:
		return line.RefundRequestID != ""
	default:
		return false
	}
}

func compareGroup(g Difference, statement, local Statement) DifferenceReason {
	if len(g.StatementRows) > 1 || len(g.LocalRows) > 1 {
		return DuplicateEntry
	}
	if len(g.LocalRows) == 0 {
		if !identifiable(statement.Type, statement.Lines[g.StatementRows[0]]) {
			return UnresolvedEntry
		}
		return MissingLocal
	}
	want := local.Lines[g.LocalRows[0]]
	if !identifiable(local.Type, want) {
		return UnresolvedEntry
	}
	if len(g.StatementRows) == 0 {
		return MissingStatement
	}
	got := statement.Lines[g.StatementRows[0]]
	conflicts := func(a, b string) bool { return a != "" && b != "" && a != b }
	if conflicts(got.Ref.OrderID, want.Ref.OrderID) || conflicts(got.Ref.TradeID, want.Ref.TradeID) ||
		conflicts(got.Ref.PaymentID, want.Ref.PaymentID) || conflicts(got.LineID, want.LineID) ||
		conflicts(got.RefundRequestID, want.RefundRequestID) {
		return ReferenceMismatch
	}
	// Omitted local measurements are not asserted. A value explicitly
	// expected by the ledger must be present and equal on the statement.
	diff := func(actual, expected *Amount) bool {
		return expected != nil && (actual == nil || *actual != *expected || expected.Currency == "")
	}
	if got.Gross.Currency == "" || got.Gross != want.Gross ||
		(got.Kind == StatementPayment && got.Gross.Minor <= 0) || (got.Kind == StatementRefund && got.Gross.Minor >= 0) ||
		diff(got.Fee, want.Fee) || diff(got.Received, want.Received) || diff(got.Balance, want.Balance) {
		return AmountMismatch
	}
	return ""
}
