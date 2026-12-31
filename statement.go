// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package paykoi

import "time"

// StatementType separates payment activity from movements on a cash account.
type StatementType string

const (
	TradeStatement StatementType = "trade"
	FundStatement  StatementType = "fund"
)

// Statement describes one account and one calendar day or month (YYYY-MM-DD
// or YYYY-MM) in the provider's billing timezone. The application must use
// the same account and period when selecting its local ledger.
type Statement struct {
	Account AccountRef
	Type    StatementType
	Period  string
	Lines   []StatementLine
}

type StatementKind string

const (
	StatementPayment StatementKind = "payment"
	StatementRefund  StatementKind = "refund"
	StatementFund    StatementKind = "fund"
	StatementOther   StatementKind = "other"
)

// StatementLine represents a single movement, never a cumulative refund.
// Gross is signed: positive for payments or inflows, negative for refunds
// or outflows. Optional amounts retain the sign supplied by the provider.
// A nil optional field is unknown, not zero.
type StatementLine struct {
	Kind                   StatementKind
	RawType                string
	LineID                 string // Provider ledger entry ID, if supplied.
	Ref                    PaymentRef
	RefundRequestID        string
	Gross                  Amount
	Received, Fee, Balance *Amount
	OccurredAt             *time.Time
}
