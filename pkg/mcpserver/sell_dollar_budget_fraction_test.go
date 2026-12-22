package mcpserver

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/satgate-io/satgate/pkg/toolcontrols"
)

func TestSellDollarBudgetCountedFraction(t *testing.T) {
	for _, tc := range []struct {
		name     string
		fraction *big.Rat
		err      error
		want     int64
	}{
		{"excess", big.NewRat(1, 3), nil, 666666667},
		{"unknown", nil, nil, 20 * units},
		{"negative", big.NewRat(-1, 3), nil, 20 * units},
		{"too-large", big.NewRat(4, 3), nil, 20 * units},
		{"error", big.NewRat(0, 1), errors.New("read unavailable"), 20 * units},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, s := sellGate(t)
			g.DollarBudgetCountedFraction = func(context.Context, GateCall, toolcontrols.DollarBudgetOrder) (*big.Rat, error) {
				return tc.fraction, tc.err
			}
			call := sellCall(ocToken(t, ocLimitDoc(0, ocEquity, "100"), ocLimitDoc(1, ocEquity, "100"), ocLimitDoc(2, ocEquity, "100")), ocEquity, `{"symbol":"AAPL","side":"sell","quantity":"3","limit_price":"6.666666666","type":"limit","time_in_force":"gfd"}`)
			a := sellAdmit(t, g, call)
			if a == nil || a.Refusal != nil || a.Detail.ClosingSellDollarBudgetExempt {
				t.Fatal("partially exempt or counted order cannot get the full exemption notice")
			}
			a.Settle(t.Context(), GateOutcome{Succeeded: true})
			if s.reserves != 3 || !ocAllEqual(ocTotals(s.MemoryStore), tc.want) {
				t.Fatalf("want each counter to reserve %d units, got %v", tc.want, ocTotals(s.MemoryStore))
			}
		})
	}
}
