package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cloudflare/circl/sign/slhdsa"
)

// The fixtures are written by: go test -run TestWriteFixtures -update
// Each run makes new keys and keeps only their public halves.
var update = flag.Bool("update", false, "write new fixtures with new keys")

const fixtureIssuer = "https://receipts.example"

// signer holds keys that live for one test run.
type signer struct {
	ed  ed25519.PrivateKey
	ml  *mldsa.PrivateKey
	slh slhdsa.PrivateKey

	edKid, mlKid, slhKid string
	keys                 []object
}

func newSigner(t testing.TB) *signer {
	t.Helper()
	edPub, ed, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	ml, err := mldsa.GenerateKey(mldsa.MLDSA65())
	must(t, err)
	slhPub, slh, err := slhdsa.GenerateKey(rand.Reader, slhdsa.SHA2_128s)
	must(t, err)
	slhRaw, err := slhPub.MarshalBinary()
	must(t, err)
	s := &signer{ed: ed, ml: ml, slh: slh, edKid: "example-ed25519-v1"}
	mlPub, slhText := b64(ml.PublicKey().Bytes()), b64(slhRaw)
	s.mlKid, s.slhKid = derivedKid(mldsaName, mlPub), derivedKid(slhdsaName, slhText)
	s.keys = []object{
		{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "kid": s.edKid, "x": b64(edPub)},
		{"kty": "AKP", "alg": mldsaName, "use": "sig", "kid": s.mlKid, "pub": mlPub},
		{"kty": "AKP", "alg": slhdsaName, "use": "sig", "kid": s.slhKid, "pub": slhText},
	}
	return s
}

// aSigner and otherSigner are made once, because SLH-DSA keys are slow to make.
var testSigners [2]struct {
	once sync.Once
	*signer
}

func aSigner(t testing.TB) *signer     { return madeOnce(t, 0) }
func otherSigner(t testing.TB) *signer { return madeOnce(t, 1) }

func madeOnce(t testing.TB, i int) *signer {
	testSigners[i].once.Do(func() { testSigners[i].signer = newSigner(t) })
	return testSigners[i].signer
}

func (s *signer) keySet(t testing.TB) []byte { return encode(t, object{"keys": s.keys}) }

// receipt makes a signed receipt that the pack checker accepts too. Its
// metadata holds what is easy to get wrong in the canonical form.
func (s *signer) receipt(t testing.TB, issuer, id string, change ...func(object)) object {
	t.Helper()
	r := object{
		"schema_version": receiptSchema, "canonicalization": "jcs-rfc8785", "hash_algorithm": "sha256",
		"signature_algorithm": "ed25519", "issuer": issuer, "issuer_kid": s.edKid, "jwks_url": issuer + keysPath,
		"receipt_id": id, "evidence_pack_id": "ep_" + id, "evidence_url": issuer + "/evidence/" + id,
		"decision": "allowed", "decision_reason": "budget_authorized", "route_or_tool": "example_tool",
		"issued_at": "2026-12-01T00:00:00Z", "policy_version": "v1",
		"attempted_amount_usd": "0.01", "remaining_budget_usd": "0.99",
		"budget":    object{"spend_mode": "evaluated", "cost_credits": 1, "credit_unit": "credit"},
		"policy":    object{"policy_id": "example", "policy_version": "v1"},
		"authority": object{"provenance_level": "verified_macaroon_caveats"},
		"metadata": object{
			"public_key_ed25519_b64": s.keys[0]["x"], "request_id": "example-request",
			"example": object{"number": json.Number("1.250e0"), "zero": json.Number("-0"), "small": json.Number("1e-7"),
				"é": "é🙂 <&>\u2028\u0001", "\ue000": "sorted after the next name", "𐀀": "sorted before the last name"},
		},
	}
	for _, f := range change {
		f(r)
	}
	message := messageOf(t, r)
	sum := sha256.Sum256(message)
	r["receipt_hash"] = "sha256:" + b64(sum[:])
	r["signature"] = "ed25519:" + b64(ed25519.Sign(s.ed, message))
	return r
}

func messageOf(t testing.TB, r object) []byte {
	t.Helper()
	unsigned := object{}
	for name, value := range r {
		if name != "receipt_hash" && name != "signature" {
			unsigned[name] = value
		}
	}
	raw, err := json.Marshal(unsigned)
	must(t, err)
	decoded, err := decodeObject(raw, maxPack)
	must(t, err)
	message, err := canonical(decoded)
	must(t, err)
	return message
}

func (s *signer) signatures(t testing.TB, r object) object {
	t.Helper()
	message := messageOf(t, r)
	sum := sha256.Sum256(message)
	ml, err := s.ml.Sign(nil, message, nil)
	must(t, err)
	slh, err := slhdsa.SignRandomized(&s.slh, rand.Reader, slhdsa.NewMessage(message), nil)
	must(t, err)
	return object{
		"format": signaturesFormat, "kind": signaturesKind, "payload_sha256": b64(sum[:]),
		"signatures": object{
			ed25519Name: object{"kid": s.edKid, "sig": b64(ed25519.Sign(s.ed, message))},
			mldsaName:   object{"kid": s.mlKid, "sig": b64(ml)},
			slhdsaName:  object{"kid": s.slhKid, "sig": b64(slh)},
		},
	}
}

func packOf(receipts ...object) object {
	first, list := receipts[0], []any{}
	for _, r := range receipts {
		list = append(list, r)
	}
	pack := object{"schema_version": packSchema, "receipts": list, "budget_state": object{
		"attempted_amount_usd": first["attempted_amount_usd"], "remaining_budget_usd": first["remaining_budget_usd"],
		"credit_unit": "credit",
	}}
	for _, name := range []string{"issuer", "receipt_id", "receipt_hash", "evidence_pack_id", "evidence_url",
		"issued_at", "decision", "decision_reason", "route_or_tool", "authority", "budget", "policy"} {
		pack[name] = first[name]
	}
	return pack
}

func TestWriteFixtures(t *testing.T) {
	if !*update {
		t.Skip("only with -update")
	}
	s := newSigner(t)
	one := s.receipt(t, fixtureIssuer, "rcpt_example-one")
	two := s.receipt(t, fixtureIssuer, "rcpt_example-two")
	for name, value := range map[string]object{
		"receipt.json": one, "pack.json": packOf(one), "pack-of-two.json": packOf(one, two),
		"signatures.json": s.signatures(t, one), "signatures-second.json": s.signatures(t, two),
		"jwks.json": {"keys": s.keys},
	} {
		must(t, os.WriteFile(filepath.Join("testdata", name), encode(t, value), 0o644))
	}
}

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	must(t, err)
	return raw
}

// edited gives a JSON file with one change.
func edited(t testing.TB, raw []byte, change func(object)) []byte {
	t.Helper()
	o, err := decodeObject(raw, maxPack)
	must(t, err)
	change(o)
	return encode(t, o)
}

// replaced fails if there is nothing to replace, so that no case is empty.
func replaced(t testing.TB, raw []byte, old, new string) []byte {
	t.Helper()
	if !bytes.Contains(raw, []byte(old)) {
		t.Fatalf("the fixture does not hold %q", old)
	}
	return bytes.Replace(raw, []byte(old), []byte(new), 1)
}

func encode(t testing.TB, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	must(t, err)
	return raw
}

func b64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
