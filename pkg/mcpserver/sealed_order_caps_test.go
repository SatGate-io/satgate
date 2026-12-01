package mcpserver

import (
	"strings"
	"testing"
)

func TestReceiptCapUnits1201(t *testing.T) {
	for _, tc := range []struct{ field, unit string }{{"dollar_amount", "USD"}, {"quantity", ""}} {
		t.Run(tc.field, func(t *testing.T) {
			h := newSpendHarness(t, strings.Replace(spendDoc200Day, "dollar_amount", tc.field, 1))
			if r := h.call(t, 1, "place_crypto_order", `{"dollar_amount":"12","quantity":"2"}`); r.Error != nil {
				t.Fatal("covered call refused")
			}
			d := allowedDecision(t, h.rec)
			if len(d.ControlLimits) != 1 || d.ControlLimits[0].Counts != tc.field || d.ControlLimits[0].Unit != tc.unit || d.ControlSpendCounts != tc.field || d.ControlSpendUnit != tc.unit {
				t.Fatal("wrong cap unit or count")
			}
		})
	}
	h := newSpendHarness(t, spendDoc200Day)
	if r := h.call(t, 1, "place_equity_order", `{"quantity":"2"}`); r.Error != nil {
		t.Fatal("uncovered call refused")
	}
	for _, d := range h.rec.decisions {
		if d.ControlLimit != "" || d.ControlSpendUnit != "" || d.ControlSpendCounts != "" || len(d.ControlLimits) != 0 {
			t.Fatal("annotation without a cap")
		}
	}
}
