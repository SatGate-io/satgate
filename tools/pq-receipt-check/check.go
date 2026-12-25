package main

const (
	valid   = "valid"
	invalid = "invalid"
	absent  = "absent"
)

type result struct {
	Result string `json:"result"`
	Reason string `json:"reason,omitempty"`
}

// report is the answer for one receipt. Fields that could not be settled are
// empty. Number counts from 1 in the order of the pack.
type report struct {
	ReceiptID string            `json:"receipt_id,omitempty"`
	Number    int               `json:"receipt_number,omitempty"`
	Count     int               `json:"receipt_count,omitempty"`
	Issuer    string            `json:"issuer,omitempty"`
	KeysOf    string            `json:"keys_of_issuer,omitempty"`
	KeysFrom  string            `json:"keys_from,omitempty"`
	Results   map[string]result `json:"signatures,omitempty"`
	AllValid  bool              `json:"all_valid"`
	Error     string            `json:"error,omitempty"`
	Scope     string            `json:"scope"`
}

// input is what a check needs. NoSignatures says why there is no signatures
// file and is empty if there is one. Keys is called at most once, and only
// when the files hold something to verify.
type input struct {
	Receipt      []byte
	Signatures   []byte
	NoSignatures string
	Issuer       string
	KeysFrom     string
	Keys         func() ([]byte, error)
}

// check gives an error only if the keys could not be had.
func check(in input) (report, error) {
	rep := report{Results: map[string]result{}, Scope: scope}
	receipts, receiptErr := readReceipts(in.Receipt, in.Issuer)
	about := func(i int) {
		rep.ReceiptID, rep.Issuer = receipts[i].id, in.Issuer
		rep.Number, rep.Count = i+1, len(receipts)
	}

	if in.NoSignatures != "" {
		reason := in.NoSignatures
		if receiptErr != nil {
			reason += "; " + receiptErr.Error()
		} else {
			about(0)
		}
		for _, name := range names {
			rep.Results[name] = result{absent, reason}
		}
		return rep, nil
	}

	sigs, err := readSignatures(in.Signatures)
	if err != nil {
		if len(receipts) == 1 {
			about(0)
		}
		for _, name := range names {
			rep.Results[name] = result{invalid, err.Error()}
		}
		return rep, nil
	}
	// refuse is for a fault that no single signature can outweigh.
	refuse := func(err error) (report, error) {
		for _, name := range names {
			rep.Results[name] = result{invalid, err.Error()}
			if _, there := sigs.entries[name]; !there {
				rep.Results[name] = result{absent, notInFile}
			}
		}
		return rep, nil
	}
	if receiptErr != nil {
		return refuse(receiptErr)
	}
	if len(receipts) == 1 {
		about(0)
	}
	chosen, err := choose(receipts, sigs.digest)
	if err != nil {
		return refuse(err)
	}
	about(chosen)
	r := receipts[chosen]
	if r.hash != "sha256:"+r.digest {
		return refuse(refusal("receipt_hash does not match the receipt"))
	}

	raw, err := in.Keys()
	if err != nil {
		return rep, err
	}
	rep.KeysOf, rep.KeysFrom = in.Issuer, in.KeysFrom
	keys, err := readKeys(raw)
	if err != nil {
		return refuse(err)
	}
	if r.jwksURL != in.Issuer+keysPath {
		return refuse(refusal("the receipt names another address for the keys than its issuer's"))
	}
	rep.AllValid = true
	for _, name := range names {
		rep.Results[name] = checkOne(name, r, sigs, keys)
		rep.AllValid = rep.AllValid && rep.Results[name].Result == valid
	}
	return rep, nil
}

const notInFile = "not in the signatures file"

func checkOne(name string, r receipt, sigs signatures, keys map[string]publicKey) result {
	s, there := sigs.entries[name]
	if !there {
		return result{absent, notInFile}
	}
	if name == ed25519Name && (s.kid != r.kid || s.sig != r.edSignature) {
		return result{invalid, "not the Ed25519 signature that the receipt carries"}
	}
	key, known := keys[s.kid]
	if !known {
		return result{invalid, "the issuer has no key with this kid"}
	}
	if key.algorithm != name {
		return result{invalid, "the key with this kid is for another algorithm"}
	}
	sig, ok := decodeBase64(s.sig, algorithms[name].signatureSize)
	if !ok {
		return result{invalid, "wrong length or encoding"}
	}
	if !algorithms[name].verify(key.raw, r.message, sig, "") {
		return result{invalid, "the signature does not match the receipt and the key"}
	}
	return result{Result: valid}
}
