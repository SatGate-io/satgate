package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
)

func cmdAgent() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "Usage: satgate-cli agent policy|simulate|promote|pack|verify")
		os.Exit(1)
	}
	if os.Args[2] == "verify" {
		agentVerify(os.Args[3:])
		return
	}
	gateway := envOr("SATGATE_GATEWAY", "http://127.0.0.1:8080")
	token := os.Getenv("SATGATE_ADMIN_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "SATGATE_ADMIN_TOKEN is required")
		os.Exit(1)
	}
	switch os.Args[2] {
	case "policy":
		agentPost(gateway, token, "/api/agent/policy", mustRead(os.Args[3:]))
	case "simulate":
		agentPost(gateway, token, "/api/agent/simulate", mustRead(os.Args[3:]))
	case "promote":
		agentPost(gateway, token, "/api/agent/promote", mustRead(os.Args[3:]))
	case "pack":
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "Usage: satgate-cli agent pack <id>")
			os.Exit(1)
		}
		agentGet(gateway, token, "/api/agent/pack/"+os.Args[3])
	default:
		fmt.Fprintf(os.Stderr, "Unknown agent command: %s\n", os.Args[2])
		os.Exit(1)
	}
}

func agentGet(gateway, token, path string) {
	req, err := http.NewRequest(http.MethodGet, gatewayAddress(gateway, path), nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, errAddress)
		os.Exit(1)
	}
	req.Header.Set("X-Admin-Token", token)
	resp, err := send(req, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		agentFailed(resp, out)
	}
	_, _ = os.Stdout.Write(out) // a signed answer keeps its bytes
}

func agentPost(gateway, token, path string, body []byte) {
	req, err := http.NewRequest(http.MethodPost, gatewayAddress(gateway, path), bytes.NewReader(body))
	if err != nil {
		fmt.Fprintln(os.Stderr, errAddress)
		os.Exit(1)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Token", token)
	resp, err := send(req, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		agentFailed(resp, out)
	}
	_, _ = os.Stdout.Write(out) // a signed answer keeps its bytes
}

// agentFailed prints what the gateway said and exits. It gives the HTTP code
// when there is nothing to print, and always for a redirect, which is not
// followed: its body need not say that the address has moved.
func agentFailed(resp *http.Response, body []byte) {
	text := withoutSecrets(resp, body)
	if text != "" {
		fmt.Println(text)
	}
	if text == "" || resp.StatusCode < 400 {
		fmt.Fprintf(os.Stderr, "HTTP %d\n", resp.StatusCode)
	}
	os.Exit(1)
}

func mustRead(args []string) []byte {
	if len(args) == 0 {
		body, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return body
	}
	if args[0] == "--json" && len(args) > 1 {
		if !json.Valid([]byte(args[1])) {
			fmt.Fprintln(os.Stderr, "invalid json")
			os.Exit(1)
		}
		return []byte(args[1])
	}
	fmt.Fprintln(os.Stderr, "pass --json '{...}' or JSON on stdin")
	os.Exit(1)
	return nil
}

func agentVerify(args []string) {
	if len(args) < 1 || len(args)%2 != 1 {
		fmt.Fprintln(os.Stderr, "Usage: satgate-cli agent verify pack.json")
		os.Exit(1)
	}
	script := os.Getenv("SATGATE_VERIFIER")
	if script == "" {
		script = "tools/verify_evidence_pack.py"
	}
	cmdArgs := []string{script, args[0]}
	seen := make(map[string]bool)
	for i := 1; i < len(args); i += 2 {
		option := args[i]
		if (option != "--opening-file" && option != "--parent-file" && option != "--result-opening-file") || seen[option] {
			fmt.Fprintln(os.Stderr, "v2_input_invalid")
			os.Exit(1)
		}
		seen[option] = true
		cmdArgs = append(cmdArgs, option, args[i+1])
	}
	if jwks := os.Getenv("SATGATE_JWKS"); jwks != "" {
		cmdArgs = append(cmdArgs, "--jwks-file", jwks, "--require-trusted-issuer")
	}
	cmd := exec.Command("python3", cmdArgs...)
	cmd.Env = withoutTokenEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	fmt.Print(string(out))
	if err != nil {
		os.Exit(1)
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
