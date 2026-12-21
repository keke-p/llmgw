// Package webauthntest is a software ES256 authenticator for tests. It
// produces what a browser's navigator.credentials.create()/get() would hand to
// the admin UI.
package webauthntest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"

	"llmgw/internal/webauthn"
)

// Authenticator holds one ES256 credential.
type Authenticator struct {
	Key          *ecdsa.PrivateKey
	CredentialID []byte
	UserHandle   []byte
	SignCount    uint32
	// Flags overrides the flags of the next ceremony when non-zero.
	Flags byte
}

// New creates an authenticator with a fresh key and credential ID.
func New() *Authenticator {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &Authenticator{Key: k, CredentialID: id}
}

// ClientData builds clientDataJSON.
func ClientData(typ, challenge, origin string) []byte {
	b, _ := json.Marshal(map[string]any{"type": typ, "challenge": challenge, "origin": origin, "crossOrigin": false})
	return b
}

func (a *Authenticator) flags(def byte) byte {
	if a.Flags != 0 {
		f := a.Flags
		a.Flags = 0
		return f
	}
	return def
}

func (a *Authenticator) authData(rpID string, flags byte, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append([]byte{}, h[:]...)
	b = append(b, flags)
	b = binary.BigEndian.AppendUint32(b, a.SignCount)
	if attested {
		b = append(b, make([]byte, 16)...) // AAGUID
		b = binary.BigEndian.AppendUint16(b, uint16(len(a.CredentialID)))
		b = append(b, a.CredentialID...)
		// The COSE key would follow; the server reads getPublicKey() instead.
	}
	return b
}

// Registration is the body the admin UI posts as "credential" to finish a
// passkey registration.
type Registration struct {
	ID                 webauthn.Bytes `json:"id"`
	ClientDataJSON     webauthn.Bytes `json:"client_data_json"`
	AuthenticatorData  webauthn.Bytes `json:"authenticator_data"`
	PublicKey          webauthn.Bytes `json:"public_key"`
	PublicKeyAlgorithm int64          `json:"public_key_algorithm"`
	Transports         []string       `json:"transports"`
}

// Register answers a creation challenge.
func (a *Authenticator) Register(rpID, origin, challenge string, userHandle []byte) Registration {
	a.UserHandle = userHandle
	spki, err := x509.MarshalPKIXPublicKey(&a.Key.PublicKey)
	if err != nil {
		panic(err)
	}
	f := a.flags(webauthn.FlagUserPresent | webauthn.FlagUserVerified | webauthn.FlagAttestedData |
		webauthn.FlagBackupEligible | webauthn.FlagBackedUp)
	return Registration{
		ID:                 a.CredentialID,
		ClientDataJSON:     ClientData("webauthn.create", challenge, origin),
		AuthenticatorData:  a.authData(rpID, f, true),
		PublicKey:          spki,
		PublicKeyAlgorithm: webauthn.AlgES256,
		Transports:         []string{"internal", "hybrid"},
	}
}

// Assertion is the body the admin UI posts to finish a passkey login.
type Assertion struct {
	ID                webauthn.Bytes `json:"id"`
	ClientDataJSON    webauthn.Bytes `json:"client_data_json"`
	AuthenticatorData webauthn.Bytes `json:"authenticator_data"`
	Signature         webauthn.Bytes `json:"signature"`
	UserHandle        webauthn.Bytes `json:"user_handle,omitempty"`
}

// Assert answers a request challenge, incrementing the signature counter.
func (a *Authenticator) Assert(rpID, origin, challenge string) Assertion {
	a.SignCount++
	ad := a.authData(rpID, a.flags(webauthn.FlagUserPresent|webauthn.FlagUserVerified), false)
	cd := ClientData("webauthn.get", challenge, origin)
	cdHash := sha256.Sum256(cd)
	d := sha256.Sum256(append(append([]byte{}, ad...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, a.Key, d[:])
	if err != nil {
		panic(err)
	}
	return Assertion{ID: a.CredentialID, ClientDataJSON: cd, AuthenticatorData: ad, Signature: sig, UserHandle: a.UserHandle}
}
