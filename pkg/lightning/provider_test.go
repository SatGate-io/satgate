package lightning

import (
	"strings"
	"testing"
)

// TestLightningProviderNameRequired rejects a whitespace provider name.
// The name "mock" still returns a provider.
func TestLightningProviderNameRequired(t *testing.T) {
	p, err := NewProvider("   ", nil)
	if err == nil || p != nil {
		t.Fatal("whitespace name returned a provider")
	}
	p, err = NewProvider("mock", nil)
	if err != nil || p == nil {
		t.Fatalf("name mock: provider=%v err=%v", p, err)
	}
}

// TestMockInvoiceOmitsPreimage: the bolt11 string does not contain the
// preimage hex. Invoice.Preimage is still set.
func TestMockInvoiceOmitsPreimage(t *testing.T) {
	inv, err := NewMockProvider().CreateInvoice(10, "memo")
	if err != nil {
		t.Fatal(err)
	}
	if inv.Preimage == "" {
		t.Fatal("Invoice.Preimage is empty")
	}
	prefix := inv.Preimage
	if len(prefix) > 32 {
		prefix = prefix[:32]
	}
	if strings.Contains(inv.Bolt11, inv.Preimage) || strings.Contains(inv.Bolt11, prefix) {
		t.Fatalf("bolt11 contains preimage hex")
	}
}
