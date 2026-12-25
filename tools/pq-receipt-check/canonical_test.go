package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	jcs "github.com/cyberphone/json-canonicalization/go/src/webpki.org/jsoncanonicalizer"
)

// The canonical form equals that of the RFC 8785 library on random objects.
func TestCanonicalEqualsLibrary(t *testing.T) {
	r := rand.New(rand.NewSource(8785))
	letters := []rune("abAB09_-\"\\/<>&\b\t\n\f\r\x00\x1f\x7f\u00e9\u20ac\u2028\u2029\ufb01\uffff\U00010000\U0001f600\U0010ffff")
	text := func() string {
		var b strings.Builder
		for range r.Intn(6) {
			b.WriteRune(letters[r.Intn(len(letters))])
		}
		return b.String()
	}
	var value func(depth int) any
	value = func(depth int) any {
		kinds := 7
		if depth > 3 {
			kinds = 5
		}
		switch r.Intn(kinds) {
		case 0:
			return nil
		case 1:
			return r.Intn(2) == 0
		case 2:
			return text()
		case 3:
			return json.Number(strconv.FormatInt(r.Int63n(2*maxInteger)-maxInteger, 10))
		case 4:
			f := math.Float64frombits(r.Uint64())
			if math.IsNaN(f) || math.IsInf(f, 0) {
				f = -0.0
			}
			return json.Number(strconv.FormatFloat(f, 'e', -1, 64))
		case 5:
			list := []any{}
			for range r.Intn(4) {
				list = append(list, value(depth+1))
			}
			return list
		}
		o := object{}
		for range r.Intn(6) {
			o[text()] = value(depth + 1)
		}
		return o
	}
	for i := range 20000 {
		o := object{"v": value(0), text(): value(0)}
		raw, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		want, err := jcs.Transform(raw)
		if err != nil {
			t.Fatalf("case %d: library: %v", i, err)
		}
		got, err := canonical(o)
		if err != nil || string(got) != string(want) {
			t.Fatalf("case %d: got %q (%v), want %q", i, got, err, want)
		}
	}
}

// A receipt file full of short members is refused in seconds, not minutes.
func TestManyMembersEndSoon(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"schema_version":"satgate.receipt.v1","issuer":"https://receipts.example","receipt_id":"rcpt_many",` +
		`"signature_algorithm":"ed25519","signature":"ed25519:x"`)
	for i := 0; b.Len() < maxPack-32; i++ {
		fmt.Fprintf(&b, `,"%s":1`, strconv.FormatInt(int64(i), 36))
	}
	b.WriteString("}")
	start := time.Now()
	_, err := readReceipts([]byte(b.String()), "https://receipts.example")
	if err == nil || !strings.Contains(err.Error(), "signed form") {
		t.Fatalf("err = %v, want the refusal of a receipt that is too large", err)
	}
	if took := time.Since(start); took > 60*time.Second {
		t.Fatalf("took %v", took)
	}
}
