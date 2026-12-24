package proxy

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/satgate-io/satgate/pkg/config"
)

const exportPath = "/api/governance/evidence-pack"

// exportGateway has one public and one capability route outside agent policies.
func exportGateway(t *testing.T, upstream string) *Gateway {
	t.Helper()
	return newTestGateway(t, &config.Config{
		Admin:     config.AdminConfig{Token: "admin-secret"},
		Upstreams: map[string]config.Upstream{"backend": {URL: upstream}},
		Routes: []config.Route{
			{Name: "open", Match: config.RouteMatch{PathPrefix: "/open"}, Upstream: "backend", Policy: config.RoutePolicy{Kind: "public"}},
			{Name: "ledger", Match: config.RouteMatch{PathPrefix: "/ledger"}, Upstream: "backend", Policy: config.RoutePolicy{Kind: "capability"}},
		},
	})
}

func exportUpstream(t *testing.T) string {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)
	return upstream.URL
}

func exportRequest(gw *Gateway, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	return rec
}

func adminGet(gw *Gateway, path string) *httptest.ResponseRecorder {
	return exportRequest(gw, http.MethodGet, path, map[string]string{"X-Admin-Token": "admin-secret"})
}

// promoteLive stages, simulates and promotes one policy and returns its id.
func promoteLive(t *testing.T, gw *Gateway, kind, prefix, upstream string) string {
	t.Helper()
	staged := agentPost(t, gw, "/api/agent/policy", map[string]string{
		"name": "agent" + strings.ReplaceAll(prefix, "/", "-"), "kind": kind, "path_prefix": prefix,
		"upstream_url": upstream, "issuer": "https://issuer.example",
	})
	var policy agentPolicy
	decode(t, staged, &policy)
	simulatedPack(t, gw, policy.ID)
	if rec := agentPost(t, gw, "/api/agent/promote", map[string]string{"policy_id": policy.ID}); rec.Code != http.StatusOK {
		t.Fatalf("promote: %d %s", rec.Code, rec.Body.String())
	}
	return policy.ID
}

func simulatedPack(t *testing.T, gw *Gateway, policyID string) string {
	t.Helper()
	sim := agentPost(t, gw, "/api/agent/simulate", map[string]string{"policy_id": policyID})
	var pack map[string]any
	decode(t, sim, &pack)
	id, _ := pack["evidence_pack_id"].(string)
	if sim.Code != http.StatusOK || id == "" {
		t.Fatalf("simulate: %d %s", sim.Code, sim.Body.String())
	}
	return id
}

// livePack makes one live call and returns the pack id its header names.
func livePack(t *testing.T, gw *Gateway, path string, wantCode int) string {
	t.Helper()
	rec := agentGet(t, gw, path)
	id := rec.Header().Get("SatGate-Evidence-Pack")
	if rec.Code != wantCode || id == "" {
		t.Fatalf("live call %s: %d, pack %q", path, rec.Code, id)
	}
	return id
}

// wantExport requires the export to be, byte for byte, the pack with this id.
func wantExport(t *testing.T, gw *Gateway, id string) []byte {
	t.Helper()
	got, want := adminGet(gw, exportPath), adminGet(gw, "/api/agent/pack/"+id)
	if want.Code != http.StatusOK {
		t.Fatalf("pack %s: %d %s", id, want.Code, want.Body.String())
	}
	if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
		t.Fatalf("export is not pack %s: %d\n got %s\nwant %s", id, got.Code, got.Body.String(), want.Body.String())
	}
	if ct := got.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	if name := got.Header().Get("Content-Disposition"); name != `attachment; filename="satgate-evidence-pack-`+id+`.json"` {
		t.Fatalf("content disposition %q does not name pack %s", name, id)
	}
	if cache := got.Header().Get("Cache-Control"); cache != "no-store" {
		t.Fatalf("a cache may keep an answer for an admin: %q", cache)
	}
	return got.Body.Bytes()
}

func wantNoExport(t *testing.T, gw *Gateway) {
	t.Helper()
	got := adminGet(gw, exportPath)
	if got.Code != http.StatusNotFound || got.Body.String() != "{\"error\":\"pack_not_found\"}\n" {
		t.Fatalf("export: %d %s, want 404 pack_not_found", got.Code, got.Body.String())
	}
}

// verifyExport saves an export to a file and checks it with the public
// verifier against the keys the gateway publishes.
func verifyExport(t *testing.T, gw *Gateway, export []byte) {
	t.Helper()
	dir := t.TempDir()
	packFile, keyFile := filepath.Join(dir, "pack.json"), filepath.Join(dir, "jwks.json")
	keys := exportRequest(gw, http.MethodGet, "/.well-known/satgate-agent-jwks.json", nil)
	if err := os.WriteFile(packFile, export, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keys.Body.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("python3", filepath.Join("..", "..", "tools", "verify_evidence_pack.py"),
		packFile, "--jwks-file", keyFile, "--require-trusted-issuer").CombinedOutput()
	var result map[string]any
	if jsonErr := json.Unmarshal(out, &result); err != nil || jsonErr != nil || result["valid"] != true || result["trusted_issuer_valid"] != true {
		t.Fatalf("verifier refused the export: %v\n%s", err, out)
	}
}

func TestEvidenceExportRequiresAdminToken(t *testing.T) {
	upstream := exportUpstream(t)
	gw := exportGateway(t, upstream)
	mint := agentPost(t, gw, "/api/capability/mint", map[string]string{"scope": "api:read", "duration": "1h"})
	var minted struct {
		Token     string `json:"token"`
		Signature string `json:"signature"`
	}
	decode(t, mint, &minted)
	if len(minted.Signature) < 12 {
		t.Fatalf("mint: %s", mint.Body.String())
	}
	for i := 0; i < 3; i++ {
		if rec := exportRequest(gw, http.MethodGet, "/ledger", map[string]string{"Authorization": "Bearer " + minted.Token}); rec.Code != http.StatusOK {
			t.Fatalf("ledger call: %d", rec.Code)
		}
	}
	promoteLive(t, gw, "public", "/orders", upstream)
	id := livePack(t, gw, "/orders", http.StatusOK)

	for name, headers := range map[string]map[string]string{
		"no token":     {"X-Tenant-ID": "acme"},
		"empty token":  {"X-Admin-Token": ""},
		"wrong token":  {"X-Admin-Token": "admin-secret-not"},
		"bearer token": {"Authorization": "Bearer admin-secret"},
	} {
		got := exportRequest(gw, http.MethodGet, exportPath, headers)
		reset := exportRequest(gw, http.MethodPost, "/api/governance/reset", headers)
		body := got.Body.String()
		for _, leak := range []string{minted.Signature[:12], "/ledger", "/orders", "receipt", id} {
			if strings.Contains(body, leak) {
				t.Errorf("%s: answer holds %q", name, leak)
			}
		}
		if got.Code != http.StatusUnauthorized || body != reset.Body.String() || got.Code != reset.Code ||
			got.Header().Get("Content-Type") != reset.Header().Get("Content-Type") || got.Header().Get("Content-Disposition") != "" {
			t.Errorf("%s: %d, %d bytes, want the reset endpoint's 401 %q", name, got.Code, len(body), reset.Body.String())
		}
	}
}

func TestEvidenceExportIsTheSignedLivePack(t *testing.T) {
	upstream := exportUpstream(t)
	gw := exportGateway(t, upstream)
	promoteLive(t, gw, "public", "/orders", upstream)
	id := livePack(t, gw, "/orders", http.StatusOK)
	export := wantExport(t, gw, id)
	verifyExport(t, gw, export)
	var pack map[string]any
	if err := json.Unmarshal(export, &pack); err != nil {
		t.Fatal(err)
	}
	if pack["decision"] != "allowed" || pack["route_or_tool"] != "/orders" || pack["upstream_contacted"] != true || intFrom(pack["upstream_status"]) != http.StatusOK {
		t.Fatalf("export does not describe the live call: %s", export)
	}
	t.Logf("export: %s", export)
}

func TestEvidenceExportDeniedCall(t *testing.T) {
	gw := exportGateway(t, exportUpstream(t))
	promoteLive(t, gw, "deny", "/blocked", "")
	export := wantExport(t, gw, livePack(t, gw, "/blocked", http.StatusForbidden))
	verifyExport(t, gw, export)
	var pack map[string]any
	if err := json.Unmarshal(export, &pack); err != nil {
		t.Fatal(err)
	}
	if pack["decision"] != "denied" || pack["upstream_contacted"] != false {
		t.Fatalf("denied call exported as %s", export)
	}
}

func TestEvidenceExportNewestLivePackOnly(t *testing.T) {
	upstream := exportUpstream(t)
	gw := exportGateway(t, upstream)
	policy := promoteLive(t, gw, "public", "/orders", upstream)
	promoteLive(t, gw, "deny", "/blocked", "")
	wantNoExport(t, gw) // only simulations so far

	first := livePack(t, gw, "/orders", http.StatusOK)
	wantExport(t, gw, first)
	second := livePack(t, gw, "/blocked", http.StatusForbidden)
	wantExport(t, gw, second)
	third := livePack(t, gw, "/orders", http.StatusOK)
	wantExport(t, gw, third)

	if sim := simulatedPack(t, gw, policy); sim == third {
		t.Fatal("simulation reused the live pack id")
	}
	wantExport(t, gw, third)
	// Reading an older pack does not make it the newest.
	adminGet(gw, "/api/agent/pack/"+first)
	wantExport(t, gw, third)
}

func TestEvidenceExportIgnoresOrdinaryTraffic(t *testing.T) {
	gw := exportGateway(t, exportUpstream(t))
	mint := agentPost(t, gw, "/api/capability/mint", map[string]string{"scope": "api:read", "duration": "1h"})
	var minted struct {
		Token string `json:"token"`
	}
	decode(t, mint, &minted)
	for _, path := range []string{"/open", "/ledger"} {
		rec := exportRequest(gw, http.MethodGet, path, map[string]string{"Authorization": "Bearer " + minted.Token})
		if rec.Code != http.StatusOK || rec.Header().Get("SatGate-Evidence-Pack") != "" {
			t.Fatalf("%s: %d, pack %q", path, rec.Code, rec.Header().Get("SatGate-Evidence-Pack"))
		}
	}
	wantNoExport(t, gw)
}

func TestEvidenceExportIgnoresTenantHeader(t *testing.T) {
	upstream := exportUpstream(t)
	gw := exportGateway(t, upstream)
	promoteLive(t, gw, "public", "/orders", upstream)
	plain := wantExport(t, gw, livePack(t, gw, "/orders", http.StatusOK))
	name := adminGet(gw, exportPath).Header().Get("Content-Disposition")
	for _, tenant := range []string{"acme", `x"; filename="other`} {
		got := exportRequest(gw, http.MethodGet, exportPath, map[string]string{"X-Admin-Token": "admin-secret", "X-Tenant-ID": tenant})
		if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), plain) || got.Header().Get("Content-Disposition") != name {
			t.Fatalf("X-Tenant-ID %q changed the answer: %d %v %s", tenant, got.Code, got.Header(), got.Body.String())
		}
	}
}

func TestEvidenceExportAfterRestart(t *testing.T) {
	upstream := exportUpstream(t)
	run := func(t *testing.T) (*Gateway, []byte) {
		gw := exportGateway(t, upstream)
		policy := promoteLive(t, gw, "public", "/orders", upstream)
		livePack(t, gw, "/orders", http.StatusOK)
		export := wantExport(t, gw, livePack(t, gw, "/orders", http.StatusOK))
		simulatedPack(t, gw, policy)
		return exportGateway(t, upstream), export
	}
	t.Run("pack folder", func(t *testing.T) {
		t.Setenv("SATGATE_AGENT_PACK_DIR", t.TempDir())
		next, export := run(t)
		if got := adminGet(next, exportPath); got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), export) {
			t.Fatalf("after restart: %d %s, want %s", got.Code, got.Body.String(), export)
		}
		verifyExport(t, next, export)
		wantExport(t, next, livePack(t, next, "/orders", http.StatusOK))
	})
	t.Run("no pack folder", func(t *testing.T) {
		t.Setenv("SATGATE_AGENT_PACK_DIR", "")
		next, _ := run(t)
		wantNoExport(t, next)
	})
}

func TestEvidenceExportDamagedRecord(t *testing.T) {
	upstream := exportUpstream(t)
	write := func(t *testing.T, path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	// change rewrites part of the newest saved pack.
	change := func(old, new string) func(t *testing.T, record, packs, older, newest string) {
		return func(t *testing.T, _, packs, _, newest string) {
			t.Helper()
			path := filepath.Join(packs, newest+".json")
			raw, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(raw), old) {
				t.Fatalf("saved pack has no %s: %v", old, err)
			}
			write(t, path, strings.ReplaceAll(string(raw), old, new))
		}
	}
	for name, damage := range map[string]func(t *testing.T, record, packs, older, newest string){
		"missing": func(t *testing.T, record, _, _, _ string) { remove(t, record) },
		"empty":   func(t *testing.T, record, _, _, _ string) { write(t, record, "") },
		"id only": func(t *testing.T, record, _, _, newest string) { write(t, record, newest) },
		"truncated": func(t *testing.T, record, _, _, _ string) {
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			write(t, record, string(raw[:len(raw)-4]))
		},
		"another id": func(t *testing.T, record, _, older, newest string) {
			raw, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			write(t, record, strings.Replace(string(raw), newest, older, 1))
		},
		"garbage": func(t *testing.T, record, _, _, _ string) { write(t, record, "\x00\xff{") },
		"path":    func(t *testing.T, record, _, older, _ string) { write(t, record, "../packs/"+older) },
		"unreadable": func(t *testing.T, record, _, _, _ string) {
			remove(t, record)
			if err := os.Mkdir(record, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"pack missing": func(t *testing.T, _, packs, _, newest string) { remove(t, filepath.Join(packs, newest+".json")) },
		"pack damaged": func(t *testing.T, _, packs, _, newest string) {
			write(t, filepath.Join(packs, newest+".json"), `{"evidence_pack_id":`)
		},
		"pack replaced by another": func(t *testing.T, _, packs, older, newest string) {
			raw, err := os.ReadFile(filepath.Join(packs, older+".json"))
			if err != nil {
				t.Fatal(err)
			}
			write(t, filepath.Join(packs, newest+".json"), string(raw))
		},
		"pack field changed":    change(`"environment":"runtime"`, `"environment":"audited"`),
		"pack field added":      change(`{"budget_state"`, `{"a":1,"budget_state"`),
		"receipt changed":       change(`"route_or_tool":"/orders"`, `"route_or_tool":"/refunds"`),
		"receipt proof removed": change(`"signature":"ed25519:`, `"signature":"`),
		"pack spaced":           change(`"settlement":false`, `"settlement": false`),
		"another signing key": func(t *testing.T, record, _, _, _ string) {
			remove(t, filepath.Join(filepath.Dir(record), "signing-key.json"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("SATGATE_AGENT_PACK_DIR", dir)
			gw := exportGateway(t, upstream)
			promoteLive(t, gw, "public", "/orders", upstream)
			older := livePack(t, gw, "/orders", http.StatusOK)
			newest := livePack(t, gw, "/orders", http.StatusOK)
			damage(t, filepath.Join(dir, "latest-live-pack"), filepath.Join(dir, "packs"), older, newest)
			next := exportGateway(t, upstream)
			wantNoExport(t, next)
			// Reading the saved pack by its id does not make it the export.
			adminGet(next, "/api/agent/pack/"+newest)
			wantNoExport(t, next)
			wantExport(t, next, livePack(t, next, "/orders", http.StatusOK))
		})
	}
}

// The record covers fields the receipt does not sign.
func TestLatestLiveRecordCoversTheWholePack(t *testing.T) {
	dir := t.TempDir()
	pub, key := loadAgentKey(dir)
	pack := map[string]any{"evidence_pack_id": "ep_1", "identity_fingerprint": "abc", "upstream_status": 200}
	path := filepath.Join(dir, "packs", "ep_1.json")
	saveLatestLive(dir, pack, key)
	if got := loadLatestLive(dir, pub); got != nil {
		t.Fatalf("record without its pack: %v", got)
	}
	for body, want := range map[string]bool{
		`{"evidence_pack_id":"ep_1","identity_fingerprint":"abc","upstream_status":200}`: true,
		`{"evidence_pack_id":"ep_1","identity_fingerprint":"abd","upstream_status":200}`: false,
		`{"evidence_pack_id":"ep_1","upstream_status":200}`:                              false,
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		got := loadLatestLive(dir, pub)
		if (got != nil) != want || want && got["identity_fingerprint"] != "abc" {
			t.Fatalf("%s: restored %v, want restored %v", body, got, want)
		}
	}

	// A record never leads outside the pack folder, signed or not.
	body := []byte(`{"evidence_pack_id":"ep_2"}`)
	record := "../ep_2\n" + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, latestLiveMessage(body)))
	for file, content := range map[string][]byte{filepath.Join(dir, "ep_2.json"): body, latestLivePath(dir): []byte(record)} {
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := loadLatestLive(dir, pub); got != nil {
		t.Fatalf("restored a file outside the pack folder: %v", got)
	}
}

// When the newest pack cannot be recorded, a restart must not fall back to
// the older one the record still named.
func TestEvidenceExportRecordWriteFails(t *testing.T) {
	upstream := exportUpstream(t)
	dir := t.TempDir()
	t.Setenv("SATGATE_AGENT_PACK_DIR", dir)
	gw := exportGateway(t, upstream)
	promoteLive(t, gw, "public", "/orders", upstream)
	livePack(t, gw, "/orders", http.StatusOK)
	if err := os.Mkdir(filepath.Join(dir, "latest-live-pack.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	wantExport(t, gw, livePack(t, gw, "/orders", http.StatusOK))
	wantNoExport(t, exportGateway(t, upstream))
}

func TestEvidenceExportConcurrentLiveCalls(t *testing.T) {
	upstream := exportUpstream(t)
	t.Setenv("SATGATE_AGENT_PACK_DIR", t.TempDir())
	gw := exportGateway(t, upstream)
	promoteLive(t, gw, "public", "/orders", upstream)
	var wg sync.WaitGroup
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			exportRequest(gw, http.MethodGet, "/orders", nil)
			adminGet(gw, exportPath)
		}()
	}
	wg.Wait()
	before, after := adminGet(gw, exportPath), adminGet(exportGateway(t, upstream), exportPath)
	if before.Code != http.StatusOK || after.Code != http.StatusOK || !bytes.Equal(before.Body.Bytes(), after.Body.Bytes()) {
		t.Fatalf("restart returned another pack: %d %s, before %d %s", after.Code, after.Body.String(), before.Code, before.Body.String())
	}
}
