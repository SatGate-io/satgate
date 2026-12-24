package main

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
)

const (
	receiptSchema = "satgate.receipt.v1"
	packSchema    = "satgate.evidence_pack.v1"

	signaturesFormat = "satgate.pq_signatures.v1"
	signaturesKind   = "receipt"

	maxPack       = 4 << 20
	maxReceipt    = 256 << 10
	maxSignatures = 16 << 10
)

var (
	receiptIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,96}$`)
	kidPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// receipt is one satgate.receipt.v1 as it was signed.
type receipt struct {
	id, kid, edSignature string
	hash, jwksURL        string // as written in the receipt
	message              []byte // the bytes that all three signatures cover
	digest               string // base64url SHA-256 of message
}

// readReceipts gives the receipts of a pack in their order, or a bare receipt
// as the only one. The first is the primary receipt, as in the pack checker.
func readReceipts(raw []byte, issuer string) ([]receipt, error) {
	doc, err := decodeObject(raw, maxPack)
	if err != nil {
		return nil, refusal("the receipt file was refused: " + err.Error())
	}
	list := []any{doc}
	switch doc["schema_version"] {
	case receiptSchema:
	case packSchema:
		list, _ = doc["receipts"].([]any)
	default:
		return nil, refusal("the receipt file is not a " + packSchema + " or a " + receiptSchema)
	}
	if len(list) == 0 {
		return nil, refusal("the pack holds no receipt")
	}
	receipts := make([]receipt, 0, len(list))
	for _, entry := range list {
		o, _ := entry.(object)
		if o["schema_version"] != receiptSchema {
			return nil, refusal("the pack holds something that is not a " + receiptSchema)
		}
		if o["issuer"] != issuer {
			return nil, refusal("the receipt names another issuer")
		}
		r, err := readReceipt(o)
		if err != nil {
			return nil, err
		}
		receipts = append(receipts, r)
	}
	return receipts, nil
}

func readReceipt(o object) (receipt, error) {
	var r receipt
	r.id, _ = o["receipt_id"].(string)
	r.kid, _ = o["issuer_kid"].(string)
	r.hash, _ = o["receipt_hash"].(string)
	r.jwksURL, _ = o["jwks_url"].(string)
	signature, _ := o["signature"].(string)
	var prefixed bool
	r.edSignature, prefixed = strings.CutPrefix(signature, "ed25519:")
	if !prefixed || o["signature_algorithm"] != "ed25519" || !receiptIDPattern.MatchString(r.id) {
		return receipt{}, refusal("the receipt has no usable id or Ed25519 signature")
	}
	delete(o, "receipt_hash")
	delete(o, "signature")
	var err error
	if r.message, err = canonical(o); err != nil || len(r.message) > maxReceipt {
		return receipt{}, refusal("the receipt cannot be put in its signed form")
	}
	sum := sha256.Sum256(r.message)
	r.digest = base64.RawURLEncoding.EncodeToString(sum[:])
	return r, nil
}

// signature is one entry of the signatures file.
type signature struct{ kid, sig string }

// signatures is a satgate.pq_signatures.v1 file. An algorithm that the file
// does not hold is missing from the map.
type signatures struct {
	digest  string
	entries map[string]signature
}

func readSignatures(raw []byte) (signatures, error) {
	refuse := func(reason string) (signatures, error) {
		return signatures{}, refusal("the signatures file was refused: " + reason)
	}
	doc, err := decodeObject(raw, maxSignatures)
	if err != nil {
		return refuse(err.Error())
	}
	digest, ok := doc["payload_sha256"].(string)
	entries, isObject := doc["signatures"].(object)
	if !ok || !isObject || len(doc) != 4 {
		return refuse("a member is missing or unknown")
	}
	if doc["format"] != signaturesFormat || doc["kind"] != signaturesKind {
		return refuse("not " + signaturesFormat + " of a receipt")
	}
	if _, ok := decodeBase64(digest, sha256.Size); !ok {
		return refuse("payload_sha256 is not a SHA-256 in base64url")
	}
	s := signatures{digest: digest, entries: map[string]signature{}}
	for name, value := range entries {
		if _, known := algorithms[name]; !known {
			return refuse("an algorithm is unknown")
		}
		entry, _ := value.(object)
		kid, hasKid := entry["kid"].(string)
		sig, hasSig := entry["sig"].(string)
		if !hasKid || !hasSig || len(entry) != 2 {
			return refuse("a signature is not exactly kid and sig")
		}
		s.entries[name] = signature{kid: kid, sig: sig}
	}
	return s, nil
}

// choose gives the index of the receipt that the signatures file belongs to.
func choose(receipts []receipt, digest string) (int, error) {
	found := -1
	for i, r := range receipts {
		if r.digest != digest {
			continue
		}
		if found >= 0 {
			return -1, refusal("two receipts in the pack have the same content")
		}
		found = i
	}
	if found < 0 {
		return -1, refusal("the signatures file does not belong to this receipt or pack")
	}
	return found, nil
}

// decodeBase64 accepts only the one unpadded base64url spelling of size bytes.
func decodeBase64(text string, size int) ([]byte, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(text)
	if err != nil || len(raw) != size || base64.RawURLEncoding.EncodeToString(raw) != text {
		return nil, false
	}
	return raw, true
}
