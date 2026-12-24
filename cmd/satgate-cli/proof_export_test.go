package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// TestMain runs the CLI itself when a test starts this binary as the CLI.
func TestMain(m *testing.M) {
	if os.Getenv("SATGATE_CLI_TEST_RUN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runProofExport runs "satgate-cli proof export" against url and returns its
// standard output and exit code.
func runProofExport(t *testing.T, url string, env ...string) (string, int) {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".satgate"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := json.Marshal(CLIConfig{CloudURL: url, APIKey: "key-1", TenantID: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".satgate", "config.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "proof", "export")
	// A run that measures coverage, as in CI, warns on stderr without GOCOVERDIR.
	cmd.Env = append([]string{"SATGATE_CLI_TEST_RUN=1", "HOME=" + home, "USERPROFILE=" + home, "GOCOVERDIR=" + t.TempDir()}, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr: %s", stderr.String())
	}
	return stdout.String(), cmd.ProcessState.ExitCode()
}

func TestProofExportAdminHeaderAndBody(t *testing.T) {
	const body = "{\"b\": 1,\n \"a\":\"<é>\"}  "
	var got *http.Request
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r
		_, _ = w.Write([]byte(body))
	}))
	defer server.Close()
	for name, tc := range map[string]struct {
		env  []string
		want []string
	}{
		"not set": {nil, nil},
		"empty":   {[]string{"SATGATE_ADMIN_TOKEN="}, nil},
		"set":     {[]string{"SATGATE_ADMIN_TOKEN=admin-secret"}, []string{"admin-secret"}},
	} {
		t.Run(name, func(t *testing.T) {
			got = nil
			out, code := runProofExport(t, server.URL, tc.env...)
			if code != 0 || out != body {
				t.Fatalf("exit %d, output %q, want %q", code, out, body)
			}
			if got.Method != http.MethodGet || got.URL.Path != "/api/governance/evidence-pack" ||
				got.Header.Get("X-API-Key") != "key-1" || got.Header.Get("X-Tenant-ID") != "acme" {
				t.Fatalf("request changed: %s %s %v", got.Method, got.URL, got.Header)
			}
			if sent := got.Header.Values("X-Admin-Token"); !slices.Equal(sent, tc.want) {
				t.Fatalf("X-Admin-Token %q, want %q", sent, tc.want)
			}
		})
	}
}

func TestProofExportFailsUnless200(t *testing.T) {
	var redirected int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected++ }))
	defer other.Close()
	for _, status := range []int{201, 204, 302, 307, 401, 404, 500, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			body := `{"error":"pack_not_found"}`
			if status == http.StatusNoContent {
				body = ""
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if status/100 == 3 {
					w.Header().Set("Location", other.URL)
				}
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			out, code := runProofExport(t, server.URL, "SATGATE_ADMIN_TOKEN=admin-secret")
			if want := fmt.Sprintf("❌ Failed to export proof (HTTP %d): %s\n", status, body); code != 1 || out != want {
				t.Fatalf("exit %d, output %q, want exit 1 and %q", code, out, want)
			}
		})
	}
	if redirected != 0 {
		t.Fatalf("the CLI followed %d redirects", redirected)
	}
}
