package main

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/cloudflare/circl/sign/slhdsa"
)

const (
	keysPath = "/.well-known/jwks.json"
	maxKeys  = 1 << 20

	ed25519Name = "Ed25519"
	mldsaName   = "ML-DSA-65"
	slhdsaName  = "SLH-DSA-SHA2-128s"
)

// trustedIssuers are the issuers whose keys are used without a further flag.
var trustedIssuers = []string{"https://mcp.satgate.io", "https://api.satgate.io"}

// algorithm holds the sizes of FIPS 186-5, 204 and 205 and the way to check
// one signature. A receipt is signed with an empty context.
type algorithm struct {
	keySize, signatureSize int
	kidPrefix              string // of a kid that is made from its key
	verify                 func(key, message, sig []byte, context string) bool
}

var names = []string{ed25519Name, mldsaName, slhdsaName}

var algorithms = map[string]algorithm{
	ed25519Name: {ed25519.PublicKeySize, ed25519.SignatureSize, "", verifyEd25519},
	mldsaName:   {1952, 3309, "mldsa65-", verifyMLDSA},
	slhdsaName:  {32, 7856, "slhsha2128s-", verifySLHDSA},
}

func verifyEd25519(key, message, sig []byte, _ string) bool {
	return ed25519.Verify(key, message, sig)
}

func verifyMLDSA(key, message, sig []byte, context string) bool {
	pub, err := mldsa.NewPublicKey(mldsa.MLDSA65(), key)
	return err == nil && mldsa.Verify(pub, message, sig, &mldsa.Options{Context: context}) == nil
}

func verifySLHDSA(key, message, sig []byte, context string) bool {
	pub := slhdsa.PublicKey{ID: slhdsa.SHA2_128s}
	return pub.UnmarshalBinary(key) == nil &&
		slhdsa.Verify(&pub, slhdsa.NewMessage(message), sig, []byte(context))
}

// publicKey is one key of the issuer, for one algorithm.
type publicKey struct {
	algorithm string
	raw       []byte
}

// readKeys reads an issuer's key set by kid. It accepts only the two kinds of
// entry that an issuer publishes, and one entry for a kid.
func readKeys(raw []byte) (map[string]publicKey, error) {
	refuse := func(reason string) (map[string]publicKey, error) {
		return nil, refusal("the key set was refused: " + reason)
	}
	doc, err := decodeObject(raw, maxKeys)
	if err != nil {
		return refuse(err.Error())
	}
	list, _ := doc["keys"].([]any)
	if len(doc) != 1 || len(list) == 0 {
		return refuse("it is not one list of keys")
	}
	keys := map[string]publicKey{}
	for _, entry := range list {
		o, _ := entry.(object)
		kid, _ := o["kid"].(string)
		if !kidPattern.MatchString(kid) {
			return refuse("a key has no usable kid")
		}
		if _, repeated := keys[kid]; repeated {
			return refuse("two keys have one kid")
		}
		name, member, size := "", "pub", 5
		switch {
		case o["kty"] == "OKP" && o["crv"] == "Ed25519" && o["alg"] == "EdDSA":
			name, member, size = ed25519Name, "x", 6
		case o["kty"] == "AKP" && (o["alg"] == mldsaName || o["alg"] == slhdsaName):
			name, _ = o["alg"].(string)
		}
		if name == "" || o["use"] != "sig" || len(o) != size {
			return refuse("a key is of an unknown kind or has an unknown member")
		}
		text, _ := o[member].(string)
		key, ok := decodeBase64(text, algorithms[name].keySize)
		if !ok {
			return refuse("a key has a wrong length or encoding")
		}
		if o["kty"] == "AKP" && kid != derivedKid(name, text) {
			return refuse("a kid does not match its key")
		}
		keys[kid] = publicKey{algorithm: name, raw: key}
	}
	return keys, nil
}

// derivedKid is the prefix and 24 bytes of the RFC 9964 thumbprint. The parts
// need no JSON escaping, so this text is the canonical form.
func derivedKid(name, pub string) string {
	sum := sha256.Sum256([]byte(`{"alg":"` + name + `","kty":"AKP","pub":"` + pub + `"}`))
	return algorithms[name].kidPrefix + hex.EncodeToString(sum[:24])
}

func trusted(issuer string) bool { return slices.Contains(trustedIssuers, issuer) }

// validIssuer accepts a bare HTTPS origin on the default port.
func validIssuer(issuer string) bool {
	u, err := url.Parse(issuer)
	return err == nil && u.Hostname() != "" && issuer == "https://"+u.Host && (u.Port() == "" || u.Port() == "443")
}

func newClient() *http.Client {
	return &http.Client{
		Timeout:       15 * time.Second, // for the whole answer, not only its start
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// fetchKeys reads the key set from the issuer's own address.
func fetchKeys(client *http.Client, issuer string) ([]byte, error) {
	res, err := client.Get(issuer + keysPath)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP status %d; a redirect is not followed", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxKeys+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxKeys {
		return nil, errors.New("the answer is too large")
	}
	return raw, nil
}
