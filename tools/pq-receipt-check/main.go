// Command pq-receipt-check checks the three signatures of a SatGate receipt:
// Ed25519, ML-DSA-65 and SLH-DSA-SHA2-128s. It checks signatures only; the
// pack checker, tools/verify_evidence_pack.py, checks everything else.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
)

const (
	exitValid    = 0
	exitNotValid = 1
	exitUsage    = 2
	exitNoKeys   = 3

	scope = "signatures only; tools/verify_evidence_pack.py checks the rest of the pack"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, newClient()))
}

func usage(w io.Writer) {
	fmt.Fprintf(w, `Checks the three signatures of a SatGate receipt.

usage: pq-receipt-check --issuer ISSUER --receipt FILE --signatures FILE [--jwks-file FILE] [--json]

  --issuer ISSUER       the issuer you trust: %s
  --allow-other-issuer  accept another HTTPS origin as --issuer
  --receipt FILE        the Evidence Pack as downloaded, or a bare receipt
  --signatures FILE     the signatures file of the receipt
  --jwks-file FILE      the issuer's key set in a local file; no network is used
  --json                print one JSON object

exit: 0 all three valid, 1 not all valid, 2 wrong use, 3 keys could not be fetched
`, strings.Join(trustedIssuers, " or "))
}

func run(args []string, stdout, stderr io.Writer, client *http.Client) int {
	flags := flag.NewFlagSet("pq-receipt-check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	issuer := flags.String("issuer", "", "")
	other := flags.Bool("allow-other-issuer", false, "")
	receiptFile := flags.String("receipt", "", "")
	signaturesFile := flags.String("signatures", "", "")
	keysFile := flags.String("jwks-file", "", "")
	asJSON := flags.Bool("json", false, "")
	wrong := func(reason string) int {
		fmt.Fprintf(stderr, "%s\n\n", reason)
		usage(stderr)
		return exitUsage
	}
	if err := flags.Parse(args); err != nil {
		return wrong(err.Error())
	}
	switch {
	case flags.NArg() != 0:
		return wrong("every file needs its flag")
	case *issuer == "" || *receiptFile == "":
		return wrong("--issuer and --receipt are needed")
	case !trusted(*issuer) && !*other:
		return wrong("--issuer is not one of the trusted issuers; another one needs --allow-other-issuer")
	case !validIssuer(*issuer):
		return wrong("--issuer must be an HTTPS origin such as " + trustedIssuers[0])
	}

	in := input{Issuer: *issuer, KeysFrom: *issuer + keysPath}
	in.Keys = func() ([]byte, error) { return fetchKeys(client, *issuer) }
	var err error
	if in.Receipt, err = readFile(*receiptFile, maxPack); err != nil {
		return wrong("--receipt cannot be read: " + err.Error())
	}
	if *keysFile != "" {
		keys, err := readFile(*keysFile, maxKeys)
		if err != nil {
			return wrong("--jwks-file cannot be read: " + err.Error())
		}
		in.KeysFrom = "local file"
		in.Keys = func() ([]byte, error) { return keys, nil }
	}
	if *signaturesFile == "" {
		in.NoSignatures = "no signatures file was given"
	} else if in.Signatures, err = readFile(*signaturesFile, maxSignatures); errors.Is(err, fs.ErrNotExist) {
		in.NoSignatures = "the signatures file does not exist"
	} else if err != nil {
		return wrong("--signatures cannot be read: " + err.Error())
	}

	rep, keysErr := check(in)
	if keysErr != nil {
		rep.Error = "the keys could not be fetched, so no signature was checked: " + keysErr.Error()
	}
	if *asJSON {
		out := json.NewEncoder(stdout)
		out.SetIndent("", "  ")
		err = out.Encode(rep)
	} else {
		err = printReport(stdout, rep)
	}
	switch {
	case keysErr != nil:
		fmt.Fprintln(stderr, rep.Error)
		return exitNoKeys
	case err != nil || !rep.AllValid:
		return exitNotValid
	}
	return exitValid
}

func printReport(w io.Writer, rep report) error {
	var b strings.Builder
	line := func(label, value, otherwise string) {
		if value == "" {
			value = otherwise
		}
		fmt.Fprintf(&b, "%s: %s\n", label, value)
	}
	id := rep.ReceiptID
	if rep.Count > 1 {
		id += fmt.Sprintf(" (receipt %d of %d in the pack)", rep.Number, rep.Count)
	}
	line("Receipt", id, "not settled")
	line("Issuer", rep.Issuer, "not settled")
	keys := ""
	if rep.KeysOf != "" {
		keys = rep.KeysOf + ", from " + rep.KeysFrom
	}
	line("Keys", keys, "not used")
	for _, name := range names {
		if r, ok := rep.Results[name]; ok && r.Reason != "" {
			line(name, r.Result+" ("+r.Reason+")", "")
		} else if ok {
			line(name, r.Result, "")
		}
	}
	line("Checked", rep.Scope, "")
	_, err := io.WriteString(w, b.String())
	return err
}

// readFile reads one byte more than the limit at most, so that the reader of
// the content refuses a file that is too large.
func readFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, limit+1))
}
