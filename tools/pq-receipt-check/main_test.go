package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// files are the inputs of one run. A nil file is not there.
type files struct{ receipt, signatures, keys []byte }

func fixtures(t testing.TB) files {
	return files{fixture(t, "receipt.json"), fixture(t, "signatures.json"), fixture(t, "jwks.json")}
}

type answer struct {
	code int
	rep  report
	text string // the lines for a reader, then the JSON
}

// letters gives the three results in order, such as "via" for valid, invalid, absent.
func (a answer) letters() string {
	var b strings.Builder
	for _, name := range names {
		b.WriteString((a.rep.Results[name].Result + "-")[:1])
	}
	return b.String()
}

// runFiles runs the command without network, once for each kind of output, and
// checks that both say the same.
func runFiles(t *testing.T, f files, extra ...string) answer {
	t.Helper()
	dir := t.TempDir()
	args := append([]string{"--issuer", fixtureIssuer, "--allow-other-issuer"}, extra...)
	for flag, content := range map[string][]byte{"--receipt": f.receipt, "--signatures": f.signatures, "--jwks-file": f.keys} {
		if content != nil {
			path := filepath.Join(dir, strings.Trim(flag, "-"))
			must(t, os.WriteFile(path, content, 0o600))
			args = append(args, flag, path)
		}
	}
	return runArgs(t, args)
}

func runArgs(t *testing.T, args []string) answer {
	t.Helper()
	var text, asJSON, stderr bytes.Buffer
	a := answer{code: run(args, &text, &stderr, newClient())}
	if again := run(append(args, "--json"), &asJSON, &stderr, newClient()); again != a.code {
		t.Fatalf("exit %d, with --json %d", a.code, again)
	}
	if a.code == exitUsage {
		if text.Len()+asJSON.Len() != 0 {
			t.Fatal("wrong use printed a result")
		}
		a.text = stderr.String()
		return a
	}
	must(t, json.Unmarshal(asJSON.Bytes(), &a.rep))
	a.text = text.String() + asJSON.String()
	for _, name := range names {
		if want := "\n" + name + ": " + a.rep.Results[name].Result; strings.Count(text.String(), want) != 1 {
			t.Fatalf("%q is not one line of\n%s", want, text.String())
		}
	}
	if a.rep.AllValid != (a.code == exitValid) || a.rep.AllValid != (a.letters() == "vvv") {
		t.Fatalf("exit %d and all_valid %v for %s", a.code, a.rep.AllValid, a.letters())
	}
	return a
}

func expect(t *testing.T, a answer, letters, reason string) {
	t.Helper()
	if a.letters() != letters || !strings.Contains(a.text, reason) {
		t.Fatalf("got %s, want %s with %q:\n%s", a.letters(), letters, reason, a.text)
	}
}

func TestAllThreeValid(t *testing.T) {
	f := fixtures(t)
	for name, raw := range map[string][]byte{"bare receipt": f.receipt, "pack": fixture(t, "pack.json")} {
		t.Run(name, func(t *testing.T) {
			f.receipt = raw
			a := runFiles(t, f)
			expect(t, a, "vvv", "Receipt: rcpt_example-one\nIssuer: "+fixtureIssuer+"\nKeys: "+fixtureIssuer+", from local file\n"+
				"Ed25519: valid\nML-DSA-65: valid\nSLH-DSA-SHA2-128s: valid\nChecked: signatures only; tools/verify_evidence_pack.py checks the rest of the pack\n")
			if a.code != 0 || a.rep.ReceiptID != "rcpt_example-one" || a.rep.Issuer != fixtureIssuer || a.rep.KeysOf != fixtureIssuer || a.rep.Scope != scope {
				t.Fatalf("exit %d, %+v", a.code, a.rep)
			}
		})
	}
	t.Run("white space and order of members", func(t *testing.T) {
		var spaced bytes.Buffer
		must(t, json.Indent(&spaced, f.signatures, "", "  "))
		expect(t, runFiles(t, files{f.receipt, append(spaced.Bytes(), '\n'), f.keys}), "vvv", "")
	})
}

// slot changes one entry of the signatures file.
func slot(name string, change func(object)) func(object) {
	return func(o object) { change(o["signatures"].(object)[name].(object)) }
}

func set(name string, value any) func(object) { return func(o object) { o[name] = value } }

func TestMissingSignatures(t *testing.T) {
	f := fixtures(t)
	t.Run("no file given", func(t *testing.T) {
		a := runFiles(t, files{f.receipt, nil, f.keys})
		expect(t, a, "aaa", "no signatures file was given")
		if a.code != 1 || a.rep.ReceiptID != "rcpt_example-one" || a.rep.KeysOf != "" {
			t.Fatalf("exit %d, %+v", a.code, a.rep)
		}
	})
	t.Run("no such file", func(t *testing.T) {
		a := runFiles(t, files{f.receipt, nil, f.keys}, "--signatures", filepath.Join(t.TempDir(), "none"))
		expect(t, a, "aaa", "the signatures file does not exist")
	})
	t.Run("and a refused receipt", func(t *testing.T) {
		expect(t, runFiles(t, files{[]byte("{}"), nil, f.keys}), "aaa", "the receipt file is not a")
	})
	t.Run("a pack of two names its primary receipt", func(t *testing.T) {
		a := runFiles(t, files{fixture(t, "pack-of-two.json"), nil, f.keys})
		expect(t, a, "aaa", "Receipt: rcpt_example-one (receipt 1 of 2 in the pack)")
	})
	t.Run("an empty file is there", func(t *testing.T) {
		expect(t, runFiles(t, files{f.receipt, []byte{}, f.keys}), "iii", "not a strict JSON object")
	})
	for i, name := range names {
		t.Run("without "+name, func(t *testing.T) {
			f := f
			f.signatures = edited(t, f.signatures, func(o object) { delete(o["signatures"].(object), name) })
			expect(t, runFiles(t, f), "vvv"[:i]+"a"+"vvv"[i+1:], notInFile)
			// What is not in the file stays absent if the rest is refused.
			f.signatures = edited(t, f.signatures, set("payload_sha256", b64(make([]byte, 32))))
			expect(t, runFiles(t, f), "iii"[:i]+"a"+"iii"[i+1:], "does not belong")
		})
	}
}

func TestOneByteChanged(t *testing.T) {
	good := fixtures(t)
	t.Run("in the receipt", func(t *testing.T) {
		// Every byte in turn. A byte of the receipt's own signature is not
		// signed itself, and concerns Ed25519 alone.
		for i := range good.receipt {
			raw := bytes.Clone(good.receipt)
			raw[i] ^= 1
			rep, err := check(input{Receipt: raw, Signatures: good.signatures, Issuer: fixtureIssuer,
				Keys: func() ([]byte, error) { return good.keys, nil }})
			if err != nil || rep.AllValid || rep.Results[ed25519Name].Result != invalid {
				t.Fatalf("byte %d: %v, %+v", i, err, rep)
			}
		}
	})
	for i, name := range names {
		for _, at := range []int{0, algorithms[name].signatureSize / 2, algorithms[name].signatureSize - 1} {
			t.Run(fmt.Sprintf("in the signature %s at %d", name, at), func(t *testing.T) {
				f := good
				f.signatures = edited(t, f.signatures, slot(name, func(o object) { o["sig"] = flipped(t, o["sig"], at) }))
				expect(t, runFiles(t, f), "vvv"[:i]+"i"+"vvv"[i+1:], "")
			})
		}
	}
	t.Run("in the signature inside the receipt", func(t *testing.T) {
		f := good
		f.receipt = edited(t, f.receipt, func(o object) {
			o["signature"] = "ed25519:" + flipped(t, strings.TrimPrefix(o["signature"].(string), "ed25519:"), 5)
		})
		expect(t, runFiles(t, f), "ivv", "not the Ed25519 signature that the receipt carries")
	})
	t.Run("in the Ed25519 signature of both files", func(t *testing.T) {
		f := good
		var sig string
		f.signatures = edited(t, f.signatures, slot(ed25519Name, func(o object) { sig = flipped(t, o["sig"], 5); o["sig"] = sig }))
		f.receipt = edited(t, f.receipt, set("signature", "ed25519:"+sig))
		expect(t, runFiles(t, f), "ivv", "does not match the receipt and the key")
	})
	key := func(i int, change func(object)) func(object) {
		return func(o object) { change(o["keys"].([]any)[i].(object)) }
	}
	t.Run("in the key Ed25519", func(t *testing.T) {
		f := good
		f.keys = edited(t, f.keys, key(0, func(o object) { o["x"] = flipped(t, o["x"], 3) }))
		expect(t, runFiles(t, f), "ivv", "does not match the receipt and the key")
	})
	for i, name := range names[1:] {
		t.Run("in the key "+name, func(t *testing.T) {
			f := good
			f.keys = edited(t, f.keys, key(i+1, func(o object) { o["pub"] = flipped(t, o["pub"], 3) }))
			expect(t, runFiles(t, f), "iii", "a kid does not match its key")
			// Under the kid of the changed key, the signature names no key.
			f.keys = edited(t, f.keys, key(i+1, func(o object) { o["kid"] = derivedKid(name, o["pub"].(string)) }))
			expect(t, runFiles(t, f), "vvv"[:i+1]+"i"+"vvv"[i+2:], "no key with this kid")
		})
	}
}

// flipped changes one byte of a base64url value.
func flipped(t testing.TB, text any, at int) string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(text.(string))
	must(t, err)
	raw[at] ^= 1
	return b64(raw)
}

func TestStrictReading(t *testing.T) {
	good := fixtures(t)
	lastBits := func(o object) { // the last letter of these lengths has unused bits
		s := o["sig"].(string)
		o["sig"] = s[:len(s)-1] + string("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"[strings.IndexByte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_", s[len(s)-1])|1])
	}
	addTo := func(suffix string) func(object) { return func(o object) { o["sig"] = o["sig"].(string) + suffix } }
	firstKey := func(change func(object)) func(object) {
		return func(o object) { change(o["keys"].([]any)[0].(object)) }
	}
	kidOf := func(t *testing.T, name string) string {
		s, err := readSignatures(good.signatures)
		must(t, err)
		return s.entries[name].kid
	}
	const twice, badList = "a member is written twice", "a key is of an unknown kind or has an unknown member"
	for _, c := range []struct {
		name            string
		change          func(*testing.T, *files)
		letters, reason string
	}{
		{"signatures: member twice", func(t *testing.T, f *files) {
			f.signatures = replaced(t, f.signatures, `"kind":"receipt"`, `"kind":"receipt","kind":"receipt"`)
		}, "iii", twice},
		{"signatures: kid twice", func(t *testing.T, f *files) {
			f.signatures = replaced(t, f.signatures, `{"kid":`, `{"kid":"x","kid":`)
		}, "iii", twice},
		{"signatures: member twice by an escape", func(t *testing.T, f *files) {
			f.signatures = replaced(t, f.signatures, `"kind":"receipt"`, `"kind":"receipt","\u006bind":"receipt"`)
		}, "iii", twice},
		{"signatures: member twice in another case", func(t *testing.T, f *files) {
			f.signatures = replaced(t, f.signatures, `"kind":"receipt"`, `"kind":"receipt","Kind":"receipt"`)
		}, "iii", twice},
		{"receipt: member twice", func(t *testing.T, f *files) {
			f.receipt = replaced(t, f.receipt, `"decision":"allowed"`, `"decision":"denied","decision":"allowed"`)
		}, "iii", twice},
		{"keys: member twice", func(t *testing.T, f *files) {
			f.keys = replaced(t, f.keys, `"use":"sig"`, `"use":"sig","use":"sig"`)
		}, "iii", twice},

		{"signatures: unknown member", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, set("note", "x"))
		}, "iii", "a member is missing or unknown"},
		{"signatures: member missing", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, func(o object) { delete(o, "kind") })
		}, "iii", "a member is missing or unknown"},
		{"signatures: unknown member in one", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(mldsaName, set("alg", mldsaName)))
		}, "iii", "not exactly kid and sig"},
		{"signatures: null in place of one", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, func(o object) { o["signatures"].(object)[slhdsaName] = nil })
		}, "iii", "not exactly kid and sig"},
		{"signatures: unknown algorithm", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, func(o object) { o["signatures"].(object)["ML-DSA-44"] = object{"kid": "a", "sig": "a"} })
		}, "iii", "an algorithm is unknown"},
		{"signatures: another format", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, set("format", "satgate.pq_signatures.v2"))
		}, "iii", "not satgate.pq_signatures.v1 of a receipt"},
		{"signatures: another kind", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, set("kind", "evidence_pack"))
		}, "iii", "not satgate.pq_signatures.v1 of a receipt"},
		{"signatures: something after the object", func(t *testing.T, f *files) {
			f.signatures = append(bytes.Clone(f.signatures), "{}"...)
		}, "iii", "not a strict JSON object"},
		{"signatures: too large", func(t *testing.T, f *files) {
			f.signatures = append(bytes.Clone(f.signatures), bytes.Repeat([]byte(" "), maxSignatures)...)
		}, "iii", "too large"},
		{"signatures: payload hash with padding", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, func(o object) { o["payload_sha256"] = o["payload_sha256"].(string) + "=" })
		}, "iii", "payload_sha256 is not"},
		{"signatures: another payload hash", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, set("payload_sha256", b64(make([]byte, 32))))
		}, "iii", "does not belong"},

		{"ML-DSA-65: one byte short", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(mldsaName, set("sig", b64(make([]byte, 3308)))))
		}, "viv", "wrong length or encoding"},
		{"SLH-DSA: one byte long", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(slhdsaName, set("sig", b64(make([]byte, 7857)))))
		}, "vvi", "wrong length or encoding"},
		{"ML-DSA-65: empty", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(mldsaName, set("sig", "")))
		}, "viv", "wrong length or encoding"},
		{"SLH-DSA: other spelling of the same bytes", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(slhdsaName, lastBits))
		}, "vvi", "wrong length or encoding"},
		{"SLH-DSA: padding", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(slhdsaName, addTo("=")))
		}, "vvi", "wrong length or encoding"},
		{"ML-DSA-65: line break in base64url", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(mldsaName, addTo("\n")))
		}, "viv", "wrong length or encoding"},

		{"ML-DSA-65: kid of no key", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(mldsaName, set("kid", "mldsa65-"+strings.Repeat("0", 48))))
		}, "viv", "no key with this kid"},
		{"SLH-DSA: kid in upper case", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(slhdsaName, func(o object) { o["kid"] = strings.ToUpper(o["kid"].(string)) }))
		}, "vvi", "no key with this kid"},
		{"Ed25519: kid of another key", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(ed25519Name, set("kid", "example-ed25519-v2")))
		}, "ivv", "not the Ed25519 signature that the receipt carries"},
		{"ML-DSA-65: kid of the SLH-DSA key", func(t *testing.T, f *files) {
			f.signatures = edited(t, f.signatures, slot(mldsaName, set("kid", kidOf(t, slhdsaName))))
		}, "viv", "for another algorithm"},

		{"keys: two with one kid", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, func(o object) { o["keys"] = append(o["keys"].([]any), o["keys"].([]any)[1]) })
		}, "iii", "two keys have one kid"},
		{"keys: Ed25519 key under the ML-DSA-65 kid", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, firstKey(set("kid", kidOf(t, mldsaName))))
		}, "iii", "two keys have one kid"},
		{"keys: only an Ed25519 key, under the ML-DSA-65 kid", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, func(o object) {
				o["keys"] = o["keys"].([]any)[:1]
				firstKey(set("kid", kidOf(t, mldsaName)))(o)
			})
		}, "iii", "for another algorithm"},
		{"keys: a private member", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, firstKey(set("d", "x")))
		}, "iii", badList},
		{"keys: another algorithm name", func(t *testing.T, f *files) {
			f.keys = replaced(t, f.keys, `"alg":"ML-DSA-65"`, `"alg":"ML-DSA-87"`)
		}, "iii", badList},
		{"keys: another use", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, firstKey(set("use", "enc")))
		}, "iii", badList},
		{"keys: a short key", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, firstKey(set("x", b64(make([]byte, 31)))))
		}, "iii", "a key has a wrong length or encoding"},
		{"keys: a key without kid", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, firstKey(func(o object) { delete(o, "kid") }))
		}, "iii", "a key has no usable kid"},
		{"keys: none", func(t *testing.T, f *files) { f.keys = []byte(`{"keys":[]}`) }, "iii", "not one list of keys"},
		{"keys: a second list", func(t *testing.T, f *files) {
			f.keys = edited(t, f.keys, set("more", []any{}))
		}, "iii", "not one list of keys"},
		{"keys: a page", func(t *testing.T, f *files) { f.keys = []byte("<html>") }, "iii", "not a strict JSON object"},

		{"receipt: another issuer", func(t *testing.T, f *files) {
			f.receipt = edited(t, f.receipt, set("issuer", "https://other.example"))
		}, "iii", "the receipt names another issuer"},
		{"receipt: receipt_hash of other content", func(t *testing.T, f *files) {
			f.receipt = edited(t, f.receipt, set("receipt_hash", "sha256:"+b64(make([]byte, 32))))
		}, "iii", "receipt_hash does not match"},
		{"receipt: no signature of its own", func(t *testing.T, f *files) {
			f.receipt = edited(t, f.receipt, func(o object) { delete(o, "signature") })
		}, "iii", "no usable id or Ed25519 signature"},
		{"receipt: half of a surrogate pair", func(t *testing.T, f *files) {
			f.receipt = replaced(t, f.receipt, `"example-request"`, `"\ud83d"`)
		}, "iii", "not a strict JSON object"},
		{"receipt: an integer that is not exact", func(t *testing.T, f *files) {
			f.receipt = replaced(t, f.receipt, `"cost_credits":1`, `"cost_credits":9007199254740993`)
		}, "iii", "a number is outside the exact range"},
		{"receipt: nested too deeply", func(t *testing.T, f *files) {
			f.receipt = replaced(t, f.receipt, `"example-request"`, strings.Repeat("[", 40)+strings.Repeat("]", 40))
		}, "iii", "nested too deeply"},
		{"receipt: another file", func(t *testing.T, f *files) { f.receipt = f.signatures }, "iii", "is not a satgate.evidence_pack.v1 or"},
		{"receipt: too large", func(t *testing.T, f *files) {
			f.receipt = append(bytes.Clone(f.receipt), bytes.Repeat([]byte(" "), maxPack)...)
		}, "iii", "too large"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := good
			c.change(t, &f)
			a := runFiles(t, f)
			expect(t, a, c.letters, c.reason)
			if a.code != exitNotValid {
				t.Fatalf("exit %d", a.code)
			}
		})
	}
}

func TestPackOfSeveralReceipts(t *testing.T) {
	two, keys := fixture(t, "pack-of-two.json"), fixture(t, "jwks.json")
	first, second := fixture(t, "signatures.json"), fixture(t, "signatures-second.json")
	t.Run("first", func(t *testing.T) {
		a := runFiles(t, files{two, first, keys})
		expect(t, a, "vvv", "Receipt: rcpt_example-one (receipt 1 of 2 in the pack)\n")
		if a.rep.Number != 1 || a.rep.Count != 2 {
			t.Fatalf("%+v", a.rep)
		}
	})
	t.Run("second", func(t *testing.T) {
		a := runFiles(t, files{two, second, keys})
		expect(t, a, "vvv", "Receipt: rcpt_example-two (receipt 2 of 2 in the pack)\n")
		if a.rep.Number != 2 || a.rep.Count != 2 {
			t.Fatalf("%+v", a.rep)
		}
	})
	t.Run("signatures of a receipt that is not in the pack", func(t *testing.T) {
		a := runFiles(t, files{fixture(t, "pack.json"), second, keys})
		expect(t, a, "iii", "does not belong to this receipt or pack")
		pack := edited(t, two, func(o object) { o["receipts"] = append(o["receipts"].([]any)[:1], o["receipts"].([]any)[0]) })
		expect(t, runFiles(t, files{pack, second, keys}), "iii", "Receipt: not settled")
	})
	t.Run("signatures of another receipt under this payload hash", func(t *testing.T) {
		own, err := readSignatures(first)
		must(t, err)
		moved := edited(t, second, set("payload_sha256", own.digest))
		expect(t, runFiles(t, files{two, moved, keys}), "iii", "Receipt: rcpt_example-one")
	})
	t.Run("one receipt twice", func(t *testing.T) {
		pack := edited(t, two, func(o object) { o["receipts"].([]any)[1] = o["receipts"].([]any)[0] })
		expect(t, runFiles(t, files{pack, first, keys}), "iii", "two receipts in the pack have the same content")
	})
	for name, c := range map[string]struct {
		change func(object)
		reason string
	}{
		"one with another issuer": {func(o object) {
			o["receipts"].([]any)[1].(object)["issuer"] = "https://other.example"
		}, "the receipt names another issuer"},
		"one of another version": {func(o object) {
			o["receipts"].([]any)[1].(object)["schema_version"] = "satgate.receipt.v2"
		}, "the pack holds something that is not"},
		"one that is no object": {func(o object) { o["receipts"].([]any)[1] = "x" }, "the pack holds something that is not"},
		"no receipt":            {set("receipts", []any{}), "the pack holds no receipt"},
		"no list":               {set("receipts", object{}), "the pack holds no receipt"},
	} {
		t.Run(name, func(t *testing.T) {
			expect(t, runFiles(t, files{edited(t, two, c.change), first, keys}), "iii", c.reason)
		})
	}
}

// TestKidDecidesTheKey has two sound keys for ML-DSA-65, as after a rotation.
func TestKidDecidesTheKey(t *testing.T) {
	f, other := fixtures(t), otherSigner(t)
	f.keys = edited(t, f.keys, func(o object) { o["keys"] = append(o["keys"].([]any), other.keys[1]) })
	expect(t, runFiles(t, f), "vvv", "")
	f.signatures = edited(t, f.signatures, slot(mldsaName, set("kid", other.mlKid)))
	expect(t, runFiles(t, f), "viv", "does not match the receipt and the key")
}

// TestReasonsHoldNoFileContent puts a word in every place that is refused.
func TestReasonsHoldNoFileContent(t *testing.T) {
	const word = "from-the-file"
	good := fixtures(t)
	for name, f := range map[string]files{
		"receipt schema":    {edited(t, good.receipt, set("schema_version", word)), good.signatures, good.keys},
		"receipt issuer":    {edited(t, good.receipt, set("issuer", "https://"+word)), good.signatures, good.keys},
		"receipt id":        {edited(t, good.receipt, set("receipt_id", word+"\n")), good.signatures, good.keys},
		"receipt text":      {append(bytes.Clone(good.receipt), word...), good.signatures, good.keys},
		"signatures member": {good.receipt, edited(t, good.signatures, set(word, word)), good.keys},
		"signatures kid":    {good.receipt, edited(t, good.signatures, slot(mldsaName, set("kid", word))), good.keys},
		"signatures format": {good.receipt, edited(t, good.signatures, set("format", word)), good.keys},
		"keys member":       {good.receipt, good.signatures, edited(t, good.keys, set(word, word))},
	} {
		t.Run(name, func(t *testing.T) {
			if a := runFiles(t, f); a.code != exitNotValid || strings.Contains(a.text, word) {
				t.Fatalf("exit %d:\n%s", a.code, a.text)
			}
		})
	}
}

func TestWrongUse(t *testing.T) {
	dir := t.TempDir()
	receipt := filepath.Join("testdata", "receipt.json")
	for name, args := range map[string][]string{
		"nothing":                   {},
		"help":                      {"-h"},
		"no receipt":                {"--issuer", trustedIssuers[0]},
		"no issuer":                 {"--receipt", receipt},
		"unknown flag":              {"--issuer", trustedIssuers[0], "--receipt", receipt, "--jwks-url", "https://x.example"},
		"file without its flag":     {"--issuer", trustedIssuers[0], "--receipt", receipt, "signatures.json"},
		"other issuer without flag": {"--issuer", fixtureIssuer, "--receipt", receipt},
		"trusted name with a slash": {"--issuer", trustedIssuers[0] + "/", "--receipt", receipt},
		"no such receipt":           {"--issuer", trustedIssuers[0], "--receipt", filepath.Join(dir, "none")},
		"receipt is a directory":    {"--issuer", trustedIssuers[0], "--receipt", dir},
		"no such key file":          {"--issuer", trustedIssuers[0], "--receipt", receipt, "--jwks-file", filepath.Join(dir, "none")},
		"signatures is a directory": {"--issuer", trustedIssuers[0], "--receipt", receipt, "--signatures", dir},
	} {
		t.Run(name, func(t *testing.T) {
			if a := runArgs(t, args); a.code != exitUsage || !strings.Contains(a.text, "usage:") {
				t.Fatalf("exit %d: %s", a.code, a.text)
			}
		})
	}
	for _, issuer := range []string{"http://receipts.example", "https://", "https://u:p@receipts.example", "https://receipts.example/",
		"https://receipts.example/path", "https://receipts.example?q", "https://receipts.example#f", "https://receipts.example:8443",
		"HTTPS://receipts.example", "receipts.example", "https://:443", "file:///etc/hosts"} {
		t.Run(issuer, func(t *testing.T) {
			a := runArgs(t, []string{"--issuer", issuer, "--allow-other-issuer", "--receipt", receipt})
			if a.code != exitUsage || !strings.Contains(a.text, "must be an HTTPS origin") {
				t.Fatalf("exit %d: %s", a.code, a.text)
			}
		})
	}
}

// TestCanonicalFormOfPublishedPacks compares the signed form with the
// receipt_hash of the sample packs that this repository publishes.
func TestCanonicalFormOfPublishedPacks(t *testing.T) {
	paths, err := filepath.Glob("../../satgate-landing/public/evidence/*-refusal-*.json")
	must(t, err)
	if len(paths) == 0 {
		t.Fatal("no sample packs")
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		must(t, err)
		pack, err := decodeObject(raw, maxPack)
		must(t, err)
		issuer, _ := pack["issuer"].(string)
		receipts, err := readReceipts(raw, issuer)
		must(t, err)
		if receipts[0].hash != "sha256:"+receipts[0].digest || receipts[0].id != pack["receipt_id"] {
			t.Errorf("%s: another canonical form", filepath.Base(path))
		}
	}
}
