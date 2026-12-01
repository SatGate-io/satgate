package lightning

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPhoenixdWalletURLEscapesHash(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.RequestURI)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	p, err := NewPhoenixdProvider(map[string]interface{}{
		"apiUrl":      srv.URL,
		"apiPassword": "dummy-password",
	})
	if err != nil {
		t.Fatalf("NewPhoenixdProvider: %v", err)
	}
	hash := "../not-a-segment"
	_, _ = p.CheckPayment(hash)

	want := "/payments/incoming/" + url.PathEscape(hash)
	if len(got) != 1 || got[0] != want {
		t.Fatalf("saw %q, want exactly one request %s", got, want)
	}
	rest := strings.TrimPrefix(got[0], "/payments/incoming/")
	if rest == got[0] || strings.Contains(rest, "/") {
		t.Fatalf("request is not one escaped segment under /payments/incoming/: %s", got[0])
	}
}

func TestPhoenixdDoesNotInventPreimage(t *testing.T) {
	const paymentHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const serialized = "lnbc1dummyinvoicenotreal"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/createinvoice" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"serialized":"` + serialized + `","paymentHash":"` + paymentHash + `"}`))
	}))
	defer srv.Close()

	p, err := NewPhoenixdProvider(map[string]interface{}{
		"apiUrl":      srv.URL,
		"apiPassword": "dummy-password",
	})
	if err != nil {
		t.Fatalf("NewPhoenixdProvider: %v", err)
	}
	inv, err := p.CreateInvoice(10, "memo")
	if err != nil {
		t.Fatalf("CreateInvoice: %v", err)
	}
	if inv.PaymentHash != paymentHash {
		t.Fatalf("PaymentHash = %q, want %q", inv.PaymentHash, paymentHash)
	}
	if inv.Preimage != "" {
		t.Fatalf("Preimage = %q, want empty", inv.Preimage)
	}
	if inv.Bolt11 != serialized {
		t.Fatalf("Bolt11 = %q, want %q", inv.Bolt11, serialized)
	}
}
