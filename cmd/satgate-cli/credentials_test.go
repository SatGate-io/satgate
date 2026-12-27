package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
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
	for _, input := range [][]string{{"--token-file", tokenFile(t)}, {"--token-file=" + tokenFile(t)}, {"sample"}} {
		out, err := runCLI(t, server.URL, nil, append([]string{"token", "validate"}, input...)...)
		if err != nil || !strings.Contains(string(out), `"valid": true`) {
			t.Fatalf("validate: %v\n%s", err, out)
		}
	}
}

func TestValidateNeverPrintsWhatTheServerSendsBack(t *testing.T) {
	const token, key = "MDAxOGxv_Y2F0-aW9u==", "sk_example/key+1"
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"refused", 400, `{"error":"bad token MDAxOGxv_Y2F0-aW9u==","code":7}`, `Invalid token (HTTP 400): {"code":7,"error":"[removed]"}`},
		{"refused-plain-reason", 401, `{"error":"expired <now> & gone"}`, `Invalid token (HTTP 401): {"error":"expired <now> & gone"}`},
		{"refused-not-json", 502, `<p>MDAxOGxv_Y2F0-aW9u==</p>`, "Invalid token (HTTP 502): \n"},
		{"refused-second-value", 400, `{} "MDAxOGxv_Y2F0-aW9u=="`, "Invalid token (HTTP 400): \n"},
		{"valid", 200, `{"valid":true,"token":"MDAxOGxv_Y2F0-aW9u==","scope":"api:read"}`, `"scope": "api:read"`},
		{"valid-nested", 200, `{"valid":true,"request":[{"MDAxOGxv_Y2F0-aW9u==":1},"x MDAxOGxv_Y2F0-aW9u%3d%3d y"]}`, `"[removed]": 1`},
		{"valid-escaped", 200, `{"valid":true,"token":"\u004dDAxOGxv_Y2F0-aW9u=="}`, `"token": "[removed]"`},
		{"valid-repeated-name", 200, `{"valid":true,"token":"MDAxOGxv_Y2F0-aW9u==","token":"none"}`, `"token": "none"`},
		{"account-key", 403, `{"seen":"Bearer sk_example/key+1","q":"sk_example%2Fkey%2B1"}`, `{"q":"[removed]","seen":"[removed]"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("the account key did not reach the server")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			// runCLI writes the address into the configuration file as it is.
			out, err := runCLI(t, server.URL+`","api_key":"`+key, nil, "token", "validate", "--token-file", path)
			if (err == nil) != (tc.status == 200) || !strings.Contains(string(out), tc.want) {
				t.Fatalf("validate: %v\n%s", err, out)
			}
			for _, secret := range []string{"MDAxOGxv", "sk_example"} {
				if strings.Contains(string(out), secret) {
					t.Fatal("the output holds a secret")
				}
			}
		})
	}
}

func TestFailedCommandsPrintNoCredential(t *testing.T) {
	const admin, key, user, password = "admin_Zm9v-secret", "sk_account-key-1", "gate-user", "pa/ss word+1"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"proof", []string{"proof", "export"}},
		{"agent-get", []string{"agent", "pack", "one"}},
		{"agent-post", []string{"agent", "policy", "--json", "{}"}},
		{"validate", []string{"token", "validate", "sample-token-value"}},
		{"status", []string{"status"}},
	} {
		for _, kind := range []string{"plain", "password", "query"} {
			inAddress := kind == "password"
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					name, word, ok := r.BasicAuth()
					sent := r.Header.Get("X-API-Key")
					if bearer, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); found {
						sent = bearer // the account key is used instead of the address
						if ok = inAddress; ok {
							name, word = user, password
						}
					}
					if want := map[string]string{"proof": key, "validate": key, "status": key}[tc.name]; sent != want {
						t.Errorf("account key: got %t, want %t", sent != "", want != "")
					}
					if ok != inAddress || ok && (name != user || word != password) {
						t.Error("the address's user name and password did not reach the server")
					}
					if got := r.URL.Query().Get("key"); (got == "query word+2") != (kind == "query") {
						t.Error("the address's query did not reach the server as it was configured")
					}
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": "refused", "address": r.RequestURI, "referer": r.Referer(), "query": r.URL.Query().Get("key"), "slug": "acme", "plan": "plan " + sent, "seen": []string{
						sent, r.Header.Get("X-API-Key"),
						r.Header.Get("X-Admin-Token"), r.Header.Get("Authorization"), strings.TrimPrefix(r.Header.Get("Authorization"), "Basic "),
						"user " + name, "word " + word, url.QueryEscape(word), url.PathEscape(word),
					}})
				}))
				defer server.Close()
				address := server.URL
				if inAddress {
					address = strings.Replace(address, "http://", "http://"+url.UserPassword(user, password).String()+"@", 1)
				}
				if kind == "query" {
					address += "/?key=query+word%2B2"
				}
				out, err := runCLI(t, address+`","api_key":"`+key, []string{"SATGATE_ADMIN_TOKEN=" + admin, "SATGATE_GATEWAY=" + address}, tc.args...)
				want := `"error":"refused"`
				if tc.name == "status" {
					want = "Status could not be read (HTTP 403)"
				}
				if err == nil || !strings.Contains(string(out), want) {
					t.Fatalf("%v\n%s", err, out)
				}
				basic := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
				for _, secret := range []string{admin, key, user, password, strings.TrimRight(basic, "="), url.QueryEscape(password), url.PathEscape(password), "query word", "query+word", "query%20word"} {
					if strings.Contains(string(out), secret) {
						t.Fatal("the output holds a credential")
					}
				}
			})
		}
	}
	// The mint command talks to a fixed address first, so only its text is checked.
	if got := withoutSecrets(&http.Response{}, []byte(`{"error":"bad header.payload.sig"}`), "header.payload.sig", ""); got != `{"error":"[removed]"}` {
		t.Fatal(got)
	}
}

// A header nobody listed counts as a credential.
func TestEveryUnknownRequestHeaderIsACredential(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://gateway.example/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Made-Up", "word-one")
	req.Header.Set("X-Tenant-ID", "acme")
	req.Header.Set("Content-Type", "application/json")
	got := withoutSecrets(&http.Response{Request: req}, []byte(`{"a":"word-one","b":"acme needs application/json"}`))
	if got != `{"a":"[removed]","b":"acme needs application/json"}` {
		t.Fatal(got)
	}
}

func TestTheConfiguredAddressIsShownWithoutItsPassword(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"slug":"acme","plan":"pro"}`) }))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	path := tokenFile(t)
	for _, tc := range []struct {
		address string
		args    []string
		want    string
	}{
		{"http://gate-user:pass-word@" + host, []string{"status"}, "Cloud:    " + server.URL + "\n"},
		{"http://gate-user:pass-word@" + host, []string{"wrap", "--token-file", path, "--", "true"}, "Gateway: " + server.URL + "\n"},
		{"http://gate-user:pass-word%zz@" + host, []string{"status"}, "the gateway address cannot be read"},
		{"http://gate-user:pass-word%zz@" + host, []string{"proof", "export"}, "the gateway address cannot be read"},
		{"http://gate-user:pass-word%zz@" + host, []string{"agent", "pack", "one"}, "the gateway address cannot be read"},
		{"http://gate-user:pass-word%zz@" + host, []string{"agent", "policy", "--json", "{}"}, "the gateway address cannot be read"},
	} {
		out, _ := runCLI(t, tc.address, []string{"SATGATE_ADMIN_TOKEN=admin", "SATGATE_GATEWAY=" + tc.address}, tc.args...)
		if !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "gate-user") || strings.Contains(string(out), "pass-word") {
			t.Errorf("%v: %s", tc.args, out)
		}
	}
}

// A request that gets no answer names the address it went to and nothing secret.
func TestAFailedConnectionPrintsNoCredential(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	gone := strings.TrimPrefix(closed.URL, "http://")
	closed.Close()
	var location string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	host := strings.TrimPrefix(server.URL, "http://")
	refused, unreadable := "http://"+gone+": dial tcp", "the gateway address cannot be read"
	for _, tc := range []struct{ name, address, location, want string }{
		{"password", "http://gate-user:pass-word@" + gone, "", refused},
		{"token alone", "http://pass-word@" + gone, "", refused},
		{"query", "http://" + gone + "/?key=pass-word&rest=", "", refused},
		{"no scheme", "gate-user:pass-word@" + gone, "", unreadable},
		{"redirect that cannot be read", "http://pass-word@" + host, "http://pass-word%zz@" + host, "http://" + host + ": the request could not be completed"},
	} {
		for _, args := range [][]string{{"status"}, {"proof", "export"}, {"agent", "pack", "one"}, {"agent", "policy", "--json", "{}"}, {"token", "validate", "sample-token-value"}} {
			t.Run(tc.name+"/"+args[0]+" "+args[len(args)-1], func(t *testing.T) {
				location = tc.location
				out, err := runCLI(t, tc.address, []string{"SATGATE_ADMIN_TOKEN=admin-word", "SATGATE_GATEWAY=" + tc.address}, args...)
				if err == nil || !strings.Contains(string(out), tc.want) {
					t.Errorf("%v: %s", err, out)
				}
				for _, secret := range []string{"gate-user", "pass-word", "admin-word"} {
					if strings.Contains(string(out), secret) {
						t.Errorf("the output holds %s", secret)
					}
				}
			})
		}
	}
	for address, want := range map[string]string{
		"https://gate-user:pass-word@gw.example/base?key=pass-word#pass-word": "https://gw.example/base",
		"gate-user:pass-word@gw.example":                                      "(address cannot be read)",
	} {
		if got := printableAddress(address); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

// What a request carries goes to the configured gateway only.
func TestNoCommandFollowsARedirect(t *testing.T) {
	var arrived atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		arrived.Add(1)
		_, _ = io.WriteString(w, `{"valid":true,"slug":"other"}`)
	}))
	defer other.Close()
	for _, args := range [][]string{{"status"}, {"proof", "export"}, {"agent", "pack", "one"}, {"agent", "policy", "--json", "{}"}, {"token", "validate", "sample-token-value"}} {
		for _, code := range []int{301, 302, 303, 307, 308} {
			for _, way := range []struct {
				sameHost bool
				body     string
			}{{false, ""}, {true, ""}, {false, "{}"}, {true, `{"error":"moved"}`}} {
				t.Run(fmt.Sprintf("%s %s/%d/%t/%s", args[0], args[len(args)-1], code, way.sameHost, way.body), func(t *testing.T) {
					arrived.Store(0)
					var asked atomic.Int32
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						asked.Add(1)
						target := "/moved"
						if !way.sameHost {
							target = strings.Replace(other.URL, "127.0.0.1", "localhost", 1) + "/moved"
						}
						if way.body != "" {
							w.Header().Set("Content-Type", "application/json") // http.Redirect then writes no page of its own
						}
						http.Redirect(w, r, target+"?key=query-word", code)
						_, _ = io.WriteString(w, way.body)
					}))
					defer server.Close()
					address := server.URL + "?key=query-word"
					out, err := runCLI(t, address+`","api_key":"account-word`, []string{"SATGATE_ADMIN_TOKEN=admin-word", "SATGATE_GATEWAY=" + address}, args...)
					if err == nil || !strings.Contains(string(out), fmt.Sprintf("HTTP %d", code)) {
						t.Errorf("%v: %s", err, out)
					}
					if asked.Load() != 1 || arrived.Load() != 0 {
						t.Errorf("the gateway was asked %d times, the other host %d times", asked.Load(), arrived.Load())
					}
					for _, secret := range []string{"query-word", "account-word", "admin-word", "sample-token-value"} {
						if strings.Contains(string(out), secret) {
							t.Errorf("the output holds %s", secret)
						}
					}
				})
			}
		}
	}
}

func TestStatusPrintsNoCredentialFromAGoodAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"slug": "acme " + r.URL.Query().Get("key"), "plan": r.Header.Get("Authorization")})
	}))
	defer server.Close()
	out, err := runCLI(t, server.URL+`/?key=query-word","api_key":"account-word`, nil, "status")
	if err != nil || strings.Count(string(out), "[removed]") != 2 || strings.Contains(string(out), "-word") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestGatewayAddress(t *testing.T) {
	for configured, want := range map[string]string{
		"https://gw.example":              "https://gw.example/api/x",
		"https://gw.example/":             "https://gw.example/api/x",
		"https://gw.example/base/":        "https://gw.example/base/api/x",
		"https://gw.example/base?key=a/b": "https://gw.example/base/api/x?key=a/b",
	} {
		if got := gatewayAddress(configured, "/api/x"); got != want {
			t.Errorf("%s: got %s, want %s", configured, got, want)
		}
	}
	req, err := http.NewRequest(http.MethodGet, "http://gw.example/?word-one&b=&c=word%2Dtwo;d=word%zz", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, seen := range []string{"word-one", "word%2Dtwo", "word-two", "word%zz"} {
		if got := secretFilter(&http.Response{Request: req})("seen " + seen); got != "[removed]" {
			t.Errorf("%s: %s", seen, got)
		}
	}
}

// An answer that can be signed is printed as it came, with or without a line
// break at its end.
func TestSignedAnswersKeepTheirBytes(t *testing.T) {
	for _, pack := range []string{`{"b":1,  "a":"<signed>"}`, "{\"b\":1,  \"a\":\"<signed>\"}\n"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, pack) }))
		for _, args := range [][]string{{"proof", "export"}, {"agent", "pack", "one"}, {"agent", "policy", "--json", "{}"}, {"agent", "simulate", "--json", "{}"}, {"agent", "promote", "--json", "{}"}} {
			out, err := runCLI(t, server.URL, []string{"SATGATE_ADMIN_TOKEN=admin", "SATGATE_GATEWAY=" + server.URL}, args...)
			if err != nil || string(out) != pack {
				t.Errorf("%v: %v\n%q", args, err, out)
			}
		}
		server.Close()
	}
}

func TestEveryCommandKeepsTheConfiguredPathAndQuery(t *testing.T) {
	var asked string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked == "" { // status asks more than once
			asked = r.RequestURI
		}
		_, _ = io.WriteString(w, `{"valid":true}`)
	}))
	defer server.Close()
	for _, tc := range []struct {
		path string
		args []string
	}{
		{"/api/cloud/tenant/info", []string{"status"}},
		{"/api/governance/evidence-pack", []string{"proof", "export"}},
		{"/api/agent/pack/one", []string{"agent", "pack", "one"}},
		{"/api/agent/policy", []string{"agent", "policy", "--json", "{}"}},
		{"/api/cloud/tokens/validate", []string{"token", "validate", "sample-token-value"}},
	} {
		for _, form := range [][2]string{{"", ""}, {"/", ""}, {"/base", ""}, {"/base/", ""}, {"", "?key=a%2Fb+c"}, {"/base/", "?key=a%2Fb+c"}} {
			asked = ""
			address := server.URL + form[0] + form[1]
			out, err := runCLI(t, address, []string{"SATGATE_ADMIN_TOKEN=admin", "SATGATE_GATEWAY=" + address}, tc.args...)
			if want := strings.TrimRight(form[0], "/") + tc.path + form[1]; err != nil || asked != want {
				t.Errorf("%v with %s%s: asked %s, want %s (%v)\n%s", tc.args, form[0], form[1], asked, want, err, out)
			}
		}
	}
}

func TestWrapReadsTokenFile(t *testing.T) {
	path := tokenFile(t)
	for _, input := range [][]string{{"--token-file", path}, {"--token-file=" + path}} {
		args := append([]string{"wrap"}, input...)
		args = append(args, "--pass-token", "--", "sh", "-c", `test -n "$http_proxy" && test "$SATGATE_TOKEN" = sample`)
		out, err := runCLI(t, "", []string{"SATGATE_TOKEN=inherited"}, args...)
		if err != nil {
			t.Fatalf("wrap: %v\n%s", err, out)
		}
	}
	// A file that cannot be read stops the command; no other token is used.
	for _, input := range [][]string{{"--token-file", path + "x"}, {"--token-file=" + path + "x"}, {"--token-file="}} {
		args := append([]string{"wrap"}, input...)
		if out, err := runCLI(t, "", []string{"SATGATE_TOKEN=inherited"}, append(args, "--", "sh", "-c", "exit 0")...); err == nil {
			t.Fatalf("wrap %v ran with another token\n%s", input, out)
		}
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
