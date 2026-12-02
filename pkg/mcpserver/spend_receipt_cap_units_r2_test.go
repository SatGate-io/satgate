package mcpserver

import (
	"testing"
	"time"
)

func TestSpendReceiptCapUnitsR2(t *testing.T) {
	t.Run("event_basis_without_currency", func(t *testing.T) {
		h := newEvHarness(t, dayDocForReceiptR2, "", nil)
		rec := &lockedRecorder{}
		h.proxy.SetEvidenceRecorder(rec)
		if r := h.call(t, evBuy("MKT-A1", "2", "0.5")); r.Error != nil {
			t.Fatal("test event order was refused")
		}
		d := allowedDecision(t, rec)
		if d.ControlSpendUnit != "" || d.ControlSpendCounts != "event_max_cost" || d.ControlWindowTotal != "1" || len(d.ControlLimits) != 1 || d.ControlLimits[0].Unit != "" || d.ControlLimits[0].Counts != "event_max_cost" {
			t.Fatal("event receipt did not name the computed basis without assuming a currency")
		}
	})
	for _, tc := range []struct{ field, unit string }{{"dollar_amount", "USD"}, {"quantity", ""}} {
		t.Run(tc.field, func(t *testing.T) {
			h := newClockedBudgetHarness(t, time.Date(2026, 12, 1, 17, 0, 0, 0, time.UTC))
			doc := `{"v":1,"spend_limits":[{"tools":["place_crypto_order"],"field":"` + tc.field + `","max":"20","window":"day"}]}`
			_, tok := sealedBudgetToken(t, "fixture", "fixture", bothTools, doc)
			if r := h.call(t, tok, 1, "place_crypto_order", `{"symbol":"BTC-USD","dollar_amount":"2","quantity":"2"}`); r.Error != nil {
				t.Fatal("test direct-field order was refused")
			}
			d := allowedDecision(t, h.rec)
			if d.ControlSpendCounts != tc.field || d.ControlSpendUnit != tc.unit || d.ControlWindowTotal != "2" || len(d.ControlLimits) != 1 || d.ControlLimits[0].Counts != tc.field || d.ControlLimits[0].Unit != tc.unit {
				t.Fatal("receipt did not name the direct field and its unit")
			}
		})
	}
}

const dayDocForReceiptR2 = `{"v":1,"spend_limits":[{"tools":["place_event_order"],"field":"dollar_amount","value":"event_max_cost","schema":"SCHEMA","max":"20","window":"day"}]}`
