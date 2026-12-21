// Package webauthn verifies WebAuthn (passkey) registrations and assertions
// for the admin login. It is a deliberately small relying-party
// implementation:
//
//   - attestation is not verified (the browser is asked for "none"); a
//     registration is trusted because it happens inside an authenticated
//     admin session;
//   - the public key comes from AuthenticatorAttestationResponse.getPublicKey()
//     as SubjectPublicKeyInfo DER, so no CBOR/COSE parsing is needed;
//   - ES256, EdDSA (Ed25519) and RS256 signatures are supported.
package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// COSE algorithm identifiers.
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// Algorithms lists the supported COSE algorithms in order of preference.
var Algorithms = []int64{AlgES256, AlgEdDSA, AlgRS256}

// Authenticator data flags.
const (
	FlagUserPresent    = 0x01
	FlagUserVerified   = 0x04
	FlagBackupEligible = 0x08
	FlagBackedUp       = 0x10
	FlagAttestedData   = 0x40
)

// ErrInvalid wraps every verification failure.
var ErrInvalid = errors.New("webauthn: invalid credential")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Bytes is a byte slice that encodes to unpadded base64url in JSON (the
// encoding WebAuthn uses) and also accepts padded input.
type Bytes []byte

// MarshalJSON implements json.Marshaler.
func (b Bytes) MarshalJSON() ([]byte, error) {
	return json.Marshal(base64.RawURLEncoding.EncodeToString(b))
}

// UnmarshalJSON implements json.Unmarshaler.
func (b *Bytes) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	v, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return fmt.Errorf("invalid base64url: %w", err)
	}
	*b = v
	return nil
}

// Encode returns the unpadded base64url form of b.
func Encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// ClientData is the parsed clientDataJSON.
type ClientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

// ParseClientData decodes clientDataJSON and checks its type.
func ParseClientData(raw []byte, wantType string) (*ClientData, error) {
	var cd ClientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return nil, invalid("clientDataJSON: %v", err)
	}
	if cd.Type != wantType {
		return nil, invalid("clientData type is %q, want %q", cd.Type, wantType)
	}
	if cd.Challenge == "" {
		return nil, invalid("clientData has no challenge")
	}
	if cd.CrossOrigin {
		return nil, invalid("cross-origin ceremonies are not allowed")
	}
	return &cd, nil
}

// CheckOrigin verifies that origin belongs to rpID: its host must be rpID or a
// subdomain of it, over https (http is accepted only for localhost).
func CheckOrigin(origin, rpID string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return invalid("malformed origin %q", origin)
	}
	host := strings.ToLower(u.Hostname())
	rpID = strings.ToLower(rpID)
	if host != rpID && !strings.HasSuffix(host, "."+rpID) {
		return invalid("origin %q does not match relying party %q", origin, rpID)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if host != "localhost" && !strings.HasSuffix(host, ".localhost") {
			return invalid("origin %q is not https", origin)
		}
	default:
		return invalid("origin %q has an unsupported scheme", origin)
	}
	return nil
}

// AuthData is the parsed authenticator data.
type AuthData struct {
	RPIDHash  []byte
	Flags     byte
	SignCount uint32
	// CredentialID is set when attested credential data is present.
	CredentialID []byte
}

// Has reports whether every bit of flag is set.
func (a *AuthData) Has(flag byte) bool { return a.Flags&flag == flag }

// ParseAuthData decodes authenticator data. Attested credential data is
// parsed only up to the credential ID; the public key is taken from
// getPublicKey() instead.
func ParseAuthData(b []byte) (*AuthData, error) {
	if len(b) < 37 {
		return nil, invalid("authenticator data too short")
	}
	ad := &AuthData{RPIDHash: b[:32], Flags: b[32], SignCount: binary.BigEndian.Uint32(b[33:37])}
	if ad.Has(FlagAttestedData) {
		rest := b[37:]
		if len(rest) < 18 {
			return nil, invalid("attested credential data too short")
		}
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		if n == 0 || len(rest) < 18+n {
			return nil, invalid("malformed credential id")
		}
		ad.CredentialID = rest[18 : 18+n]
	}
	return ad, nil
}

// CheckRP verifies the RP ID hash and that the user was present and verified.
func (a *AuthData) CheckRP(rpID string) error {
	want := sha256.Sum256([]byte(rpID))
	if subtle.ConstantTimeCompare(a.RPIDHash, want[:]) != 1 {
		return invalid("rpIdHash does not match %q", rpID)
	}
	if !a.Has(FlagUserPresent) {
		return invalid("user presence flag not set")
	}
	if !a.Has(FlagUserVerified) {
		return invalid("user verification flag not set")
	}
	return nil
}

// ParsePublicKey parses an SPKI DER public key and checks that it fits alg.
func ParsePublicKey(spki []byte, alg int64) (crypto.PublicKey, error) {
	pub, err := x509.ParsePKIXPublicKey(spki)
	if err != nil {
		return nil, invalid("public key: %v", err)
	}
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if alg != AlgES256 || k.Curve != elliptic.P256() {
			return nil, invalid("ECDSA key must be P-256 with ES256")
		}
	case ed25519.PublicKey:
		if alg != AlgEdDSA {
			return nil, invalid("Ed25519 key must be used with EdDSA")
		}
	case *rsa.PublicKey:
		if alg != AlgRS256 || k.N.BitLen() < 2048 {
			return nil, invalid("RSA key must be at least 2048 bits with RS256")
		}
	default:
		return nil, invalid("unsupported public key type %T", pub)
	}
	return pub, nil
}

// VerifyAssertion checks an assertion signature over
// authenticatorData || SHA-256(clientDataJSON).
func VerifyAssertion(spki []byte, alg int64, authData, clientDataJSON, sig []byte) error {
	pub, err := ParsePublicKey(spki, alg)
	if err != nil {
		return err
	}
	cdHash := sha256.Sum256(clientDataJSON)
	msg := bytes.Join([][]byte{authData, cdHash[:]}, nil)
	ok := false
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		d := sha256.Sum256(msg)
		ok = ecdsa.VerifyASN1(k, d[:], sig)
	case ed25519.PublicKey:
		ok = ed25519.Verify(k, msg, sig)
	case *rsa.PublicKey:
		d := sha256.Sum256(msg)
		ok = rsa.VerifyPKCS1v15(k, crypto.SHA256, d[:], sig) == nil
	}
	if !ok {
		return invalid("signature verification failed")
	}
	return nil
}
