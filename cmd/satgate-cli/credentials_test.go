package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func runCLI(t *testing.T, gateway string, env []string, args ...string) ([]byte, error) {
	t.Helper()
	home := t.TempDir()
	cfg := []byte(`{"cloud_url":` + `"` + gateway + `"}`)
	if err := os.Mkdir(filepath.Join(home, ".satgate"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".satgate", "config.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append([]string{"SATGATE_CLI_TEST_RUN=1", "HOME=" + home, "USERPROFILE=" + home,
		"GOCOVERDIR=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "NO_PROXY=*"}, env...)
	return cmd.CombinedOutput()
}

func tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("sample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidateReadsTokenFile(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["token"] != "sample" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"valid":true}`)
	}))
	defer server.Close()
	for _, input := range [][]string{{"--token-file", tokenFile(t)}, {"sample"}} {
		out, err := runCLI(t, server.URL, nil, append([]string{"token", "validate"}, input...)...)
		if err != nil || !strings.Contains(string(out), `"valid": true`) {
			t.Fatalf("validate: %v\n%s", err, out)
		}
	}
}

func TestWrapReadsTokenFile(t *testing.T) {
	out, err := runCLI(t, "", nil, "wrap", "--token-file", tokenFile(t), "--", "sh", "-c", `test -n "$http_proxy"`)
	if err != nil {
		t.Fatalf("wrap: %v\n%s", err, out)
	}
}

func TestWrapTokenEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, "unset"},
		{"opt-in", []string{"--token", "chosen", "--pass-token"}, "chosen"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"wrap"}, tc.args...)
			args = append(args, "--", "sh", "-c", `test "${SATGATE_TOKEN-unset}" = "$1" && test -n "$http_proxy"`, "sh", tc.want)
			out, err := runCLI(t, "", []string{"SATGATE_TOKEN=inherited"}, args...)
			if err != nil {
				t.Fatalf("wrap: %v\n%s", err, out)
			}
		})
	}
}

func TestVerifierDoesNotInheritToken(t *testing.T) {
	verifier := filepath.Join(t.TempDir(), "verify.py")
	if err := os.WriteFile(verifier, []byte("import os\nassert 'SATGATE_TOKEN' not in os.environ\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "", []string{"SATGATE_VERIFIER=" + verifier, "SATGATE_TOKEN=sample"}, "agent", "verify", "sample.json")
	if err != nil {
		t.Fatalf("verify: %v\n%s", err, out)
	}
}

func TestWrapProxyAuth(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("curl is not installed")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("Authorization") != "Bearer sample" {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	script := `set -eu
case "$http_proxy" in http://*@127.0.0.1:*) ;; *) exit 2 ;; esac
plain="http://${http_proxy#*@}"
for option in '' --proxytunnel; do
    code=$("$1" --noproxy '' --max-time 2 -s -o /dev/null -w '%{http_code}:%{http_connect}' --proxy "$plain" $option "$2" || :)
    case "$code" in 407:000|000:407) ;; *) exit 3 ;; esac
done
"$1" --noproxy '' --max-time 2 -fsS --proxy "$http_proxy" "$2"`
	out, err := runCLI(t, server.URL, nil, "wrap", "--token", "sample", "--proxy-auth", "--", "sh", "-c", script, "sh", curl, server.URL)
	if err != nil {
		t.Fatalf("wrap: %v\n%s", err, out)
	}
}
