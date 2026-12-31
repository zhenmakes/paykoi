// Copyright 2026 zhenmakes
// SPDX-License-Identifier: Apache-2.0

package alipaybarcode

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/zhenmakes/paykoi"
)

type lookupFunc func(paykoi.PaymentRef) (paykoi.PaymentSnapshot, error)

func (f lookupFunc) Lookup(_ context.Context, ref paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
	return f(ref)
}

func payment() paykoi.PaymentSnapshot {
	return paykoi.PaymentSnapshot{
		Account: paykoi.AccountRef{Provider: "alipay", Environment: "sandbox", AppID: "12345", MerchantID: "67890"},
		Ref:     paykoi.PaymentRef{OrderID: "P1", TradeID: "T1"},
		Amount:  paykoi.Amount{Minor: 123, Currency: paykoi.CNY},
		State:   paykoi.PaymentPending,
	}
}

func TestConfirmPaid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := payment()
		order := paykoi.PaymentRef{OrderID: s.Ref.OrderID}
		start, calls := time.Now(), 0
		lookup := lookupFunc(func(ref paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
			calls++
			if time.Since(start) != time.Duration(calls)*5*time.Second {
				t.Fatal("unexpected lookup time")
			}
			want, result := order, s
			switch calls {
			case 1:
				result.Ref.TradeID = ""
			case 2:
				// The second lookup establishes the trade ID.
			case 3:
				want, result.State = s.Ref, paykoi.PaymentPaid
			default:
				t.Fatal("queried after payment")
			}
			if ref != want {
				t.Fatal("lost order or trade reference")
			}
			return result, nil
		})
		got, err := Confirm(t.Context(), lookup, s.Account, order, s.Amount)
		if err != nil || calls != 3 || got.State != paykoi.PaymentPaid || got.Ref != s.Ref {
			t.Fatalf("expected verified payment after three lookups, got %s, %v", got.State, err)
		}
	})
}

func TestConfirmStops(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   paykoi.PaymentState
		err     error
		queries int
	}{
		{"limit", paykoi.PaymentPending, nil, 12},
		{"unknown", paykoi.PaymentUnknown, nil, 1},
		{"closed", paykoi.PaymentClosed, nil, 1},
		{"lookup error", paykoi.PaymentPaid, paykoi.ErrInvalidSignature, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := payment()
				s.State = tc.state
				start, calls := time.Now(), 0
				lookup := lookupFunc(func(paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
					calls++
					if calls > tc.queries {
						t.Fatal("unexpected extra lookup")
					}
					return s, tc.err
				})
				got, err := Confirm(t.Context(), lookup, s.Account, s.Ref, s.Amount)
				if !errors.Is(err, tc.err) || calls != tc.queries || time.Since(start) != time.Duration(tc.queries)*5*time.Second {
					t.Fatalf("stopped after %d lookups, %v", calls, err)
				}
				if (err == nil && got != s) || (err != nil && got.State != paykoi.PaymentUnknown) {
					t.Fatal("unexpected final snapshot")
				}
			})
		})
	}
}

func TestConfirmCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := payment()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(7*time.Second, cancel)
		start, calls := time.Now(), 0
		lookup := lookupFunc(func(paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
			calls++
			return s, nil
		})
		got, err := Confirm(ctx, lookup, s.Account, paykoi.PaymentRef{OrderID: s.Ref.OrderID}, s.Amount)
		if !errors.Is(err, context.Canceled) || calls != 1 || time.Since(start) != 7*time.Second ||
			got.State != paykoi.PaymentUnknown || got.Ref != s.Ref {
			t.Fatal("cancellation must interrupt the wait and preserve the pinned reference")
		}
	})
}

func TestConfirmMismatch(t *testing.T) {
	for name, change := range map[string]func(*paykoi.PaymentSnapshot){
		"merchant": func(s *paykoi.PaymentSnapshot) { s.Account.MerchantID = "99999" },
		"grant":    func(s *paykoi.PaymentSnapshot) { s.Account.AuthorizedAppID = "12345" },
		"order":    func(s *paykoi.PaymentSnapshot) { s.Ref.OrderID = "P2" },
		"trade":    func(s *paykoi.PaymentSnapshot) { s.Ref.TradeID = "T2" },
		"missing":  func(s *paykoi.PaymentSnapshot) { s.Ref.TradeID = "" },
		"amount":   func(s *paykoi.PaymentSnapshot) { s.Amount.Minor++ },
		"currency": func(s *paykoi.PaymentSnapshot) { s.Amount.Currency = "USD" },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := payment()
				for _, ref := range []paykoi.PaymentRef{s.Ref, {OrderID: s.Ref.OrderID}} {
					calls, stopAt := 0, 1
					bad := s
					if ref.TradeID == "" {
						stopAt, bad.State = 2, paykoi.PaymentPaid
					}
					change(&bad)
					lookup := lookupFunc(func(paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
						calls++
						if calls > stopAt {
							t.Fatal("queried again after a mismatch")
						}
						if calls < stopAt {
							return s, nil
						}
						return bad, nil
					})
					got, err := Confirm(t.Context(), lookup, s.Account, ref, s.Amount)
					if !errors.Is(err, paykoi.ErrInvalidResponse) || got.State != paykoi.PaymentUnknown || got.Ref != s.Ref {
						t.Fatal("accepted mismatched lookup")
					}
				}
			})
		})
	}
}

func TestConfirmRequiresLocalOrder(t *testing.T) {
	s := payment()
	lookup := lookupFunc(func(paykoi.PaymentRef) (paykoi.PaymentSnapshot, error) {
		t.Fatal("queried without a complete local order")
		return s, nil
	})
	for _, input := range []paykoi.PaymentSnapshot{
		{Account: s.Account, Ref: paykoi.PaymentRef{TradeID: "T1"}, Amount: s.Amount},
		{Account: s.Account, Ref: s.Ref},
		{Ref: s.Ref, Amount: s.Amount},
	} {
		if _, err := Confirm(t.Context(), lookup, input.Account, input.Ref, input.Amount); !errors.Is(err, paykoi.ErrInvalidRequest) {
			t.Error("incomplete input should fail before lookup")
		}
	}
}
