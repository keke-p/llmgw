package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"testing"

	"llmgw/internal/config"
	"llmgw/internal/webauthn/webauthntest"
)

const (
	testRPID   = "localhost"
	testOrigin = "http://localhost:4000"
)

func jsonBody(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// registerPasskey runs a registration ceremony in a's session.
func registerPasskey(t *testing.T, a *adminClient, auth *webauthntest.Authenticator, name string) (*http.Response, map[string]any) {
	t.Helper()
	resp, out := a.do("POST", "/admin/api/passkeys/register/begin", "")
	if resp.StatusCode != 200 {
		t.Fatalf("register begin: %d %v", resp.StatusCode, out)
	}
	pk := out["publicKey"].(map[string]any)
	user := pk["user"].(map[string]any)
	handle, err := base64.RawURLEncoding.DecodeString(user["id"].(string))
	if err != nil || len(handle) != 32 {
		t.Fatalf("user handle %v: %v", user["id"], err)
	}
	if rp := pk["rp"].(map[string]any); rp["id"] != testRPID {
		t.Fatalf("rp = %v", rp)
	}
	reg := auth.Register(testRPID, testOrigin, pk["challenge"].(string), handle)
	return a.do("POST", "/admin/api/passkeys/register/finish", jsonBody(t, map[string]any{"name": name, "credential": reg}))
}

// passkeyLogin runs a login ceremony; mutate may alter the assertion.
func passkeyLogin(t *testing.T, a *adminClient, auth *webauthntest.Authenticator, mutate func(*webauthntest.Assertion)) (*http.Response, map[string]any) {
	t.Helper()
	resp, out := a.do("POST", "/admin/api/login/passkey/begin", "")
	if resp.StatusCode != 200 {
		t.Fatalf("login begin: %d %v", resp.StatusCode, out)
	}
	pk := out["publicKey"].(map[string]any)
	if pk["rpId"] != testRPID || pk["userVerification"] != "required" {
		t.Fatalf("request options = %v", pk)
	}
	as := auth.Assert(testRPID, testOrigin, pk["challenge"].(string))
	if mutate != nil {
		mutate(&as)
	}
	resp, out = a.do("POST", "/admin/api/login/passkey/finish", jsonBody(t, as))
	if resp.StatusCode == 200 {
		a.csrf, _ = out["csrf_token"].(string)
	}
	return resp, out
}

func newClient(t *testing.T, base string) *adminClient {
	jar, _ := cookiejar.New(nil)
	return &adminClient{t: t, base: base, c: &http.Client{Jar: jar}}
}

func TestPasskeyRegistrationAndLogin(t *testing.T) {
	h, a := newAdminHarness(t, func(c *config.Config) { c.WebAuthnRPID = testRPID })
	a.login(adminPassword)
	auth := webauthntest.New()

	if resp, out := registerPasskey(t, a, auth, "MacBook"); resp.StatusCode != 201 || out["name"] != "MacBook" {
		t.Fatalf("register: %d %v", resp.StatusCode, out)
	}
	resp, out := a.do("GET", "/admin/api/passkeys", "")
	list := out["data"].([]any)
	if resp.StatusCode != 200 || len(list) != 1 {
		t.Fatalf("list: %d %v", resp.StatusCode, out)
	}
	p := list[0].(map[string]any)
	if p["name"] != "MacBook" || p["rp_id"] != testRPID || p["backup_eligible"] != true {
		t.Errorf("passkey = %v", p)
	}
	// The same credential cannot be registered twice and appears in excludeCredentials.
	if resp, _ := registerPasskey(t, a, auth, "again"); resp.StatusCode != 409 {
		t.Errorf("duplicate register: %d", resp.StatusCode)
	}
	_, out = a.do("POST", "/admin/api/passkeys/register/begin", "")
	if ex := out["publicKey"].(map[string]any)["excludeCredentials"].([]any); len(ex) != 1 {
		t.Errorf("excludeCredentials = %v", ex)
	}
	// The admin list shows the passkey count.
	_, out = a.do("GET", "/admin/api/admins", "")
	if n := out["data"].([]any)[0].(map[string]any)["passkeys"]; n != float64(1) {
		t.Errorf("admins passkeys = %v", n)
	}

	// Login with the passkey from a fresh browser.
	b := newClient(t, h.gw.URL)
	if resp, _ := b.do("GET", "/admin/api/session", ""); resp.StatusCode != 401 {
		t.Fatalf("fresh client: %d", resp.StatusCode)
	}
	resp, out = passkeyLogin(t, b, auth, nil)
	if resp.StatusCode != 200 || out["username"] != "admin" || b.csrf == "" {
		t.Fatalf("passkey login: %d %v", resp.StatusCode, out)
	}
	if resp, _ := b.do("POST", "/admin/api/keys", `{"name":"via-passkey"}`); resp.StatusCode != 201 {
		t.Errorf("use session: %d", resp.StatusCode)
	}
	_, out = a.do("GET", "/admin/api/passkeys", "")
	if out["data"].([]any)[0].(map[string]any)["last_used_at"] == nil {
		t.Error("last_used_at not set")
	}

	// A challenge is single-use.
	c := newClient(t, h.gw.URL)
	_, out = c.do("POST", "/admin/api/login/passkey/begin", "")
	as := auth.Assert(testRPID, testOrigin, out["publicKey"].(map[string]any)["challenge"].(string))
	if resp, _ := c.do("POST", "/admin/api/login/passkey/finish", jsonBody(t, as)); resp.StatusCode != 200 {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	if resp, _ := c.do("POST", "/admin/api/login/passkey/finish", jsonBody(t, as)); resp.StatusCode != 401 {
		t.Errorf("replayed challenge: %d", resp.StatusCode)
	}

	// Deleting the passkey disables it.
	id := int64(p["id"].(float64))
	if resp, _ := a.do("DELETE", "/admin/api/passkeys/"+itoa(id), ""); resp.StatusCode != 204 {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp, _ := passkeyLogin(t, newClient(t, h.gw.URL), auth, nil); resp.StatusCode != 401 {
		t.Errorf("deleted passkey still works: %d", resp.StatusCode)
	}
}

func TestPasskeyLoginFailures(t *testing.T) {
	h, a := newAdminHarness(t, func(c *config.Config) { c.WebAuthnRPID = testRPID })
	a.login(adminPassword)
	auth := webauthntest.New()
	if resp, _ := registerPasskey(t, a, auth, ""); resp.StatusCode != 201 {
		t.Fatalf("register: %d", resp.StatusCode)
	}
	if resp, _ := passkeyLogin(t, newClient(t, h.gw.URL), auth, nil); resp.StatusCode != 200 {
		t.Fatalf("login: %d", resp.StatusCode)
	}

	// Each failure counts towards the login rate limit (5 per 15 minutes).
	cases := map[string]func(*webauthntest.Assertion){
		"wrong origin": func(as *webauthntest.Assertion) {
			as.ClientDataJSON = webauthntest.ClientData("webauthn.get", challengeOf(t, as), "https://evil.example")
		},
		"wrong user handle": func(as *webauthntest.Assertion) { as.UserHandle = []byte("someone-else") },
		"bad signature":     func(as *webauthntest.Assertion) { as.Signature[len(as.Signature)-1] ^= 1 },
		"unknown passkey":   func(as *webauthntest.Assertion) { as.ID = []byte("nope") },
		"replayed counter":  func(as *webauthntest.Assertion) {},
	}
	for name, mutate := range cases {
		c := newClient(t, h.gw.URL)
		if name == "replayed counter" {
			auth.SignCount = 0 // Assert increments it to the stored value (1)
		}
		if resp, _ := passkeyLogin(t, c, auth, mutate); resp.StatusCode != 401 {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	resp, _ := newClient(t, h.gw.URL).do("POST", "/admin/api/login/passkey/begin", "")
	if resp.StatusCode != 429 || resp.Header.Get("Retry-After") == "" {
		t.Errorf("after 5 failures: %d", resp.StatusCode)
	}
	_, out := a.do("GET", "/admin/api/audit-logs", "")
	failures := 0
	for _, e := range out["data"].([]any) {
		if e.(map[string]any)["action"] == "login.failure" {
			failures++
		}
	}
	if failures != 5 {
		t.Errorf("audited failures = %d", failures)
	}
}

func challengeOf(t *testing.T, as *webauthntest.Assertion) string {
	var cd struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(as.ClientDataJSON, &cd); err != nil {
		t.Fatal(err)
	}
	return cd.Challenge
}

func TestPasskeyRegistrationChecks(t *testing.T) {
	_, a := newAdminHarness(t, func(c *config.Config) { c.WebAuthnRPID = testRPID })
	a.login(adminPassword)

	finish := func(mutate func(*webauthntest.Registration)) int {
		_, out := a.do("POST", "/admin/api/passkeys/register/begin", "")
		pk := out["publicKey"].(map[string]any)
		handle, _ := base64.RawURLEncoding.DecodeString(pk["user"].(map[string]any)["id"].(string))
		reg := webauthntest.New().Register(testRPID, testOrigin, pk["challenge"].(string), handle)
		mutate(&reg)
		resp, _ := a.do("POST", "/admin/api/passkeys/register/finish", jsonBody(t, map[string]any{"credential": reg}))
		return resp.StatusCode
	}
	cases := map[string]func(*webauthntest.Registration){
		"unknown challenge": func(r *webauthntest.Registration) {
			r.ClientDataJSON = webauthntest.ClientData("webauthn.create", "bogus", testOrigin)
		},
		"wrong rp": func(r *webauthntest.Registration) {
			*r = webauthntest.New().Register("evil.example", testOrigin, challengeOfReg(t, r), nil)
		},
		"credential id mismatch": func(r *webauthntest.Registration) { r.ID = []byte("other") },
		"bad public key":         func(r *webauthntest.Registration) { r.PublicKey = []byte("junk") },
		"no user verification": func(r *webauthntest.Registration) {
			w := webauthntest.New()
			w.Flags = 0x01 | 0x40
			*r = w.Register(testRPID, testOrigin, challengeOfReg(t, r), nil)
		},
	}
	for name, mutate := range cases {
		if code := finish(mutate); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code := finish(func(*webauthntest.Registration) {}); code != 201 {
		t.Errorf("valid: %d", code)
	}
}

func challengeOfReg(t *testing.T, r *webauthntest.Registration) string {
	var cd struct {
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal(r.ClientDataJSON, &cd); err != nil {
		t.Fatal(err)
	}
	return cd.Challenge
}

func TestPasskeyDefaultRPIDIsHost(t *testing.T) {
	_, a := newAdminHarness(t, nil)
	a.login(adminPassword)
	_, out := a.do("POST", "/admin/api/passkeys/register/begin", "")
	if rp := out["publicKey"].(map[string]any)["rp"].(map[string]any); rp["id"] != "127.0.0.1" {
		t.Errorf("rp = %v", rp)
	}
}

func TestAdminDeletesOtherAdminsPasskeys(t *testing.T) {
	h, a := newAdminHarness(t, func(c *config.Config) { c.WebAuthnRPID = testRPID })
	a.login(adminPassword)
	resp, out := a.do("POST", "/admin/api/admins", `{"username":"bob","password":"bob-password-123"}`)
	if resp.StatusCode != 201 {
		t.Fatalf("create bob: %d %v", resp.StatusCode, out)
	}
	bobID := int64(out["id"].(float64))

	bob := newClient(t, h.gw.URL)
	if resp, _ := bob.do("POST", "/admin/api/login", `{"username":"bob","password":"bob-password-123"}`); resp.StatusCode != 200 {
		t.Fatal("bob login")
	}
	_, out = bob.do("GET", "/admin/api/session", "")
	bob.csrf = out["csrf_token"].(string)
	auth := webauthntest.New()
	if resp, _ := registerPasskey(t, bob, auth, "phone"); resp.StatusCode != 201 {
		t.Fatalf("bob register: %d", resp.StatusCode)
	}
	if resp, out := passkeyLogin(t, newClient(t, h.gw.URL), auth, nil); resp.StatusCode != 200 || out["username"] != "bob" {
		t.Fatalf("bob passkey login: %d %v", resp.StatusCode, out)
	}

	// The bulk endpoint is for other admins only, and the per-passkey endpoint
	// only reaches the caller's own passkeys.
	_, out = a.do("GET", "/admin/api/admins", "")
	adminID := int64(out["data"].([]any)[0].(map[string]any)["id"].(float64))
	if resp, _ := a.do("DELETE", "/admin/api/admins/"+itoa(adminID)+"/passkeys", ""); resp.StatusCode != 400 {
		t.Errorf("self bulk delete: %d", resp.StatusCode)
	}
	_, out = bob.do("GET", "/admin/api/passkeys", "")
	bobPasskey := int64(out["data"].([]any)[0].(map[string]any)["id"].(float64))
	if resp, _ := a.do("DELETE", "/admin/api/passkeys/"+itoa(bobPasskey), ""); resp.StatusCode != 404 {
		t.Errorf("deleting another admin's passkey via own endpoint: %d", resp.StatusCode)
	}

	resp, out = a.do("DELETE", "/admin/api/admins/"+itoa(bobID)+"/passkeys", "")
	if resp.StatusCode != 200 || out["deleted"] != float64(1) {
		t.Fatalf("bulk delete: %d %v", resp.StatusCode, out)
	}
	if resp, _ := bob.do("GET", "/admin/api/session", ""); resp.StatusCode != 401 {
		t.Errorf("bob's session survived: %d", resp.StatusCode)
	}
	if resp, _ := passkeyLogin(t, newClient(t, h.gw.URL), auth, nil); resp.StatusCode != 401 {
		t.Errorf("bob's passkey still works: %d", resp.StatusCode)
	}
}

func TestPasskeyNotAvailableWithTrustHeader(t *testing.T) {
	_, a := newAdminHarness(t, func(c *config.Config) {
		c.AdminTrustHeader = "X-Forwarded-User"
		c.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("::1/128")}
	})
	if resp, _ := a.do("POST", "/admin/api/passkeys/register/begin", "", "X-Forwarded-User", "alice"); resp.StatusCode != 400 {
		t.Errorf("register via trusted header: %d", resp.StatusCode)
	}
}
