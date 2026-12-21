package webauthn_test

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"testing"

	"llmgw/internal/webauthn"
	"llmgw/internal/webauthn/webauthntest"
)

func TestCheckOrigin(t *testing.T) {
	cases := []struct {
		origin, rp string
		ok         bool
	}{
		{"https://llm.example.com", "llm.example.com", true},
		{"https://llm.example.com:8443", "llm.example.com", true},
		{"https://LLM.example.com", "llm.example.com", true},
		{"https://admin.llm.example.com", "llm.example.com", true},
		{"https://llm.example.com", "example.com", true},
		{"https://evil-llm.example.com", "llm.example.com", false},
		{"https://example.com", "llm.example.com", false},
		{"http://llm.example.com", "llm.example.com", false},
		{"http://localhost:4000", "localhost", true},
		{"ftp://llm.example.com", "llm.example.com", false},
		{"llm.example.com", "llm.example.com", false},
	}
	for _, c := range cases {
		if err := webauthn.CheckOrigin(c.origin, c.rp); (err == nil) != c.ok {
			t.Errorf("CheckOrigin(%q, %q) = %v, want ok=%v", c.origin, c.rp, err, c.ok)
		}
	}
}

func TestParseClientData(t *testing.T) {
	cd := webauthntest.ClientData("webauthn.get", "abc", "https://x")
	if _, err := webauthn.ParseClientData(cd, "webauthn.create"); !errors.Is(err, webauthn.ErrInvalid) {
		t.Fatalf("wrong type accepted: %v", err)
	}
	got, err := webauthn.ParseClientData(cd, "webauthn.get")
	if err != nil || got.Challenge != "abc" || got.Origin != "https://x" {
		t.Fatalf("got %+v, %v", got, err)
	}
	cross, _ := json.Marshal(map[string]any{"type": "webauthn.get", "challenge": "abc", "origin": "https://x", "crossOrigin": true})
	if _, err := webauthn.ParseClientData(cross, "webauthn.get"); err == nil {
		t.Fatal("crossOrigin accepted")
	}
}

func TestRegistrationAndAssertion(t *testing.T) {
	a := webauthntest.New()
	reg := a.Register("example.com", "https://example.com", "chal", []byte("user"))
	ad, err := webauthn.ParseAuthData(reg.AuthenticatorData)
	if err != nil {
		t.Fatal(err)
	}
	if err := ad.CheckRP("example.com"); err != nil {
		t.Fatal(err)
	}
	if err := ad.CheckRP("evil.com"); err == nil {
		t.Fatal("wrong rp accepted")
	}
	if string(ad.CredentialID) != string(a.CredentialID) {
		t.Fatal("credential id mismatch")
	}
	if !ad.Has(webauthn.FlagBackupEligible) {
		t.Fatal("BE flag lost")
	}

	as := a.Assert("example.com", "https://example.com", "chal2")
	if err := webauthn.VerifyAssertion(reg.PublicKey, webauthn.AlgES256, as.AuthenticatorData, as.ClientDataJSON, as.Signature); err != nil {
		t.Fatal(err)
	}
	// Tampered client data.
	bad := append([]byte{}, as.ClientDataJSON...)
	bad[len(bad)-2] ^= 1
	if err := webauthn.VerifyAssertion(reg.PublicKey, webauthn.AlgES256, as.AuthenticatorData, bad, as.Signature); err == nil {
		t.Fatal("tampered client data accepted")
	}
	// Algorithm mismatch.
	if err := webauthn.VerifyAssertion(reg.PublicKey, webauthn.AlgRS256, as.AuthenticatorData, as.ClientDataJSON, as.Signature); err == nil {
		t.Fatal("algorithm mismatch accepted")
	}
	// Missing user verification.
	a.Flags = webauthn.FlagUserPresent
	as = a.Assert("example.com", "https://example.com", "chal3")
	ad, _ = webauthn.ParseAuthData(as.AuthenticatorData)
	if err := ad.CheckRP("example.com"); err == nil {
		t.Fatal("UV not required")
	}
}

func message(authData, clientData []byte) []byte {
	h := sha256.Sum256(clientData)
	return append(append([]byte{}, authData...), h[:]...)
}

func TestEd25519AndRSA(t *testing.T) {
	authData := make([]byte, 37)
	cd := []byte(`{}`)
	msg := message(authData, cd)

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	spki, _ := x509.MarshalPKIXPublicKey(pub)
	if err := webauthn.VerifyAssertion(spki, webauthn.AlgEdDSA, authData, cd, ed25519.Sign(priv, msg)); err != nil {
		t.Fatal(err)
	}

	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	spki, _ = x509.MarshalPKIXPublicKey(&rk.PublicKey)
	d := sha256.Sum256(msg)
	sig, _ := rsa.SignPKCS1v15(rand.Reader, rk, crypto.SHA256, d[:])
	if err := webauthn.VerifyAssertion(spki, webauthn.AlgRS256, authData, cd, sig); err != nil {
		t.Fatal(err)
	}

	small, _ := rsa.GenerateKey(rand.Reader, 1024)
	spki, _ = x509.MarshalPKIXPublicKey(&small.PublicKey)
	if _, err := webauthn.ParsePublicKey(spki, webauthn.AlgRS256); err == nil {
		t.Fatal("1024-bit RSA accepted")
	}
}

func TestBytesJSON(t *testing.T) {
	var b webauthn.Bytes
	if err := json.Unmarshal([]byte(`"AQID"`), &b); err != nil || string(b) != "\x01\x02\x03" {
		t.Fatal(b, err)
	}
	if err := json.Unmarshal([]byte(`"AQI="`), &b); err != nil || string(b) != "\x01\x02" {
		t.Fatal(b, err)
	}
	out, _ := json.Marshal(webauthn.Bytes{0xfb, 0xff})
	if string(out) != `"-_8"` {
		t.Fatal(string(out))
	}
}
