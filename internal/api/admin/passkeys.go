package admin

import (
	"bytes"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"llmgw/internal/store"
	"llmgw/internal/webauthn"
)

// Passkey (WebAuthn) login for administrators. A passkey is registered from
// an authenticated session and can then be used instead of the password.
// Login is usernameless: the browser offers the passkeys it holds for this
// site (discoverable credentials).
func (a *API) registerPasskeys(mux *http.ServeMux) {
	mux.HandleFunc("POST /admin/api/login/passkey/begin", a.public(a.passkeyLoginBegin))
	mux.HandleFunc("POST /admin/api/login/passkey/finish", a.public(a.passkeyLoginFinish))

	mux.HandleFunc("GET /admin/api/passkeys", a.protected(a.listPasskeys))
	mux.HandleFunc("POST /admin/api/passkeys/register/begin", a.protected(a.passkeyRegisterBegin))
	mux.HandleFunc("POST /admin/api/passkeys/register/finish", a.protected(a.passkeyRegisterFinish))
	mux.HandleFunc("DELETE /admin/api/passkeys/{id}", a.protected(a.deletePasskey))
	mux.HandleFunc("DELETE /admin/api/admins/{id}/passkeys", a.protected(a.deleteAdminPasskeys))
}

const (
	rpName             = "llmgw"
	ceremonyTTL        = 5 * time.Minute
	maxCeremonies      = 1000
	maxPasskeyNameLen  = 64
	maxCredentialIDLen = 1023
	defaultPasskeyName = "パスキー"
)

// rpID is the WebAuthn relying party ID: LLMGW_WEBAUTHN_RP_ID, or the host
// name the admin UI was opened with.
func (a *API) rpID(r *http.Request) string {
	if a.WebAuthnRPID != "" {
		return strings.ToLower(a.WebAuthnRPID)
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// ---- pending ceremonies ----------------------------------------------------

const (
	ceremonyRegister = "register"
	ceremonyLogin    = "login"
)

// ceremony is an issued challenge waiting for the browser's answer.
type ceremony struct {
	kind    string
	adminID int64 // registration only
	rpID    string
	expires time.Time
}

// ceremonies holds issued challenges in memory; each is used at most once.
type ceremonies struct {
	mu sync.Mutex
	m  map[string]ceremony
}

func (c *ceremonies) put(challenge string, v ceremony, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]ceremony{}
	}
	if len(c.m) >= maxCeremonies {
		for k, e := range c.m {
			if !now.Before(e.expires) {
				delete(c.m, k)
			}
		}
		for k := range c.m { // still full: drop an arbitrary one
			if len(c.m) < maxCeremonies {
				break
			}
			delete(c.m, k)
		}
	}
	c.m[challenge] = v
}

func (c *ceremonies) take(challenge string, now time.Time) (ceremony, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[challenge]
	if !ok {
		return ceremony{}, false
	}
	delete(c.m, challenge)
	return v, now.Before(v.expires)
}

func (a *API) newChallenge(v ceremony) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	ch := webauthn.Encode(b)
	now := a.Clock.Now()
	v.expires = now.Add(ceremonyTTL)
	a.ceremonies.put(ch, v, now)
	return ch, nil
}

// ---- JSON shapes (PublicKeyCredential*OptionsJSON) ---------------------------

type credentialDescriptor struct {
	Type string         `json:"type"`
	ID   webauthn.Bytes `json:"id"`
}

type creationOptions struct {
	Challenge string `json:"challenge"`
	RP        struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"rp"`
	User struct {
		ID          webauthn.Bytes `json:"id"`
		Name        string         `json:"name"`
		DisplayName string         `json:"displayName"`
	} `json:"user"`
	PubKeyCredParams       []map[string]any       `json:"pubKeyCredParams"`
	Timeout                int64                  `json:"timeout"`
	ExcludeCredentials     []credentialDescriptor `json:"excludeCredentials"`
	AuthenticatorSelection map[string]any         `json:"authenticatorSelection"`
	Attestation            string                 `json:"attestation"`
}

type requestOptions struct {
	Challenge        string                 `json:"challenge"`
	RPID             string                 `json:"rpId"`
	Timeout          int64                  `json:"timeout"`
	UserVerification string                 `json:"userVerification"`
	AllowCredentials []credentialDescriptor `json:"allowCredentials"`
}

// ---- registration ------------------------------------------------------------

func requirePasswordSession(w http.ResponseWriter, act *actor) bool {
	if act.Session == nil {
		writeError(w, http.StatusBadRequest, "not_supported", "passkeys require a login session (not available with the trusted header)")
		return false
	}
	return true
}

func (a *API) passkeyRegisterBegin(w http.ResponseWriter, r *http.Request, act *actor) {
	if !requirePasswordSession(w, act) {
		return
	}
	handle, err := a.Store.AdminUserHandle(r.Context(), act.AdminID)
	if err != nil {
		a.Log.Error("load webauthn user handle", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	ids, err := a.Store.PasskeyCredentialIDs(r.Context(), act.AdminID)
	if err != nil {
		a.Log.Error("list passkeys", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	rpID := a.rpID(r)
	ch, err := a.newChallenge(ceremony{kind: ceremonyRegister, adminID: act.AdminID, rpID: rpID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	o := creationOptions{Challenge: ch, Timeout: ceremonyTTL.Milliseconds(), Attestation: "none",
		ExcludeCredentials: []credentialDescriptor{}}
	o.RP.ID, o.RP.Name = rpID, rpName
	o.User.ID, o.User.Name, o.User.DisplayName = handle, act.Name, act.Name
	for _, alg := range webauthn.Algorithms {
		o.PubKeyCredParams = append(o.PubKeyCredParams, map[string]any{"type": "public-key", "alg": alg})
	}
	for _, id := range ids {
		o.ExcludeCredentials = append(o.ExcludeCredentials, credentialDescriptor{Type: "public-key", ID: id})
	}
	o.AuthenticatorSelection = map[string]any{"residentKey": "required", "requireResidentKey": true, "userVerification": "required"}
	writeJSON(w, http.StatusOK, map[string]any{"publicKey": o})
}

type registerFinishRequest struct {
	Name       string `json:"name"`
	Credential struct {
		ID                 webauthn.Bytes `json:"id"`
		ClientDataJSON     webauthn.Bytes `json:"client_data_json"`
		AuthenticatorData  webauthn.Bytes `json:"authenticator_data"`
		PublicKey          webauthn.Bytes `json:"public_key"`
		PublicKeyAlgorithm int64          `json:"public_key_algorithm"`
		Transports         []string       `json:"transports"`
	} `json:"credential"`
}

func validPasskeyName(s string) bool {
	if utf8.RuneCountInString(s) > maxPasskeyNameLen {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func (a *API) passkeyRegisterFinish(w http.ResponseWriter, r *http.Request, act *actor) {
	if !requirePasswordSession(w, act) {
		return
	}
	var req registerFinishRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		req.Name = defaultPasskeyName
	}
	if !validPasskeyName(req.Name) {
		writeError(w, http.StatusBadRequest, "invalid_request", "name must be at most 64 characters without control characters")
		return
	}
	c := req.Credential
	rpID, err := a.verifyRegistration(r, act, c.ClientDataJSON, c.AuthenticatorData, c.ID, c.PublicKey, c.PublicKeyAlgorithm)
	if err != nil {
		a.audit(r, act.Name, "passkey.register_failure", "admin", strconv.FormatInt(act.AdminID, 10), map[string]any{"error": err.Error()})
		writeError(w, http.StatusBadRequest, "invalid_passkey", err.Error())
		return
	}
	ad, _ := webauthn.ParseAuthData(c.AuthenticatorData) // verified above
	transports := []string{}
	for _, t := range c.Transports {
		if len(transports) < 8 && len(t) <= 32 && validPasskeyName(t) {
			transports = append(transports, t)
		}
	}
	p := &store.Passkey{AdminID: act.AdminID, CredentialID: c.ID, PublicKey: c.PublicKey, Algorithm: c.PublicKeyAlgorithm,
		RPID: rpID, SignCount: ad.SignCount, Transports: transports, Name: req.Name,
		BackupEligible: ad.Has(webauthn.FlagBackupEligible), BackedUp: ad.Has(webauthn.FlagBackedUp)}
	id, err := a.Store.CreatePasskey(r.Context(), p)
	if errors.Is(err, store.ErrConflict) {
		writeError(w, http.StatusConflict, "conflict", "this passkey is already registered")
		return
	}
	if err != nil {
		a.Log.Error("create passkey", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	a.audit(r, act.Name, "passkey.register", "passkey", strconv.FormatInt(id, 10), map[string]any{"name": req.Name, "rp_id": rpID})
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "name": req.Name})
}

// verifyRegistration checks a creation response against its challenge and
// returns the RP ID it was made for.
func (a *API) verifyRegistration(r *http.Request, act *actor, clientDataJSON, authData, credID, publicKey []byte, alg int64) (string, error) {
	cd, err := webauthn.ParseClientData(clientDataJSON, "webauthn.create")
	if err != nil {
		return "", err
	}
	cer, ok := a.ceremonies.take(cd.Challenge, a.Clock.Now())
	if !ok || cer.kind != ceremonyRegister || cer.adminID != act.AdminID {
		return "", errors.New("unknown or expired challenge; start the registration again")
	}
	if err := webauthn.CheckOrigin(cd.Origin, cer.rpID); err != nil {
		return "", err
	}
	ad, err := webauthn.ParseAuthData(authData)
	if err != nil {
		return "", err
	}
	if err := ad.CheckRP(cer.rpID); err != nil {
		return "", err
	}
	if len(credID) == 0 || len(credID) > maxCredentialIDLen || !bytes.Equal(ad.CredentialID, credID) {
		return "", errors.New("credential id does not match the authenticator data")
	}
	if _, err := webauthn.ParsePublicKey(publicKey, alg); err != nil {
		return "", err
	}
	return cer.rpID, nil
}

// ---- login -------------------------------------------------------------------

func (a *API) passkeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if wait, blocked := a.limiter.blocked(a.clientIP(r), a.Clock.Now()); blocked {
		w.Header().Set("Retry-After", retryAfter(wait))
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "too many failed login attempts; try again later")
		return
	}
	rpID := a.rpID(r)
	ch, err := a.newChallenge(ceremony{kind: ceremonyLogin, rpID: rpID})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"publicKey": requestOptions{Challenge: ch, RPID: rpID,
		Timeout: ceremonyTTL.Milliseconds(), UserVerification: "required", AllowCredentials: []credentialDescriptor{}}})
}

type loginFinishRequest struct {
	ID                webauthn.Bytes `json:"id"`
	ClientDataJSON    webauthn.Bytes `json:"client_data_json"`
	AuthenticatorData webauthn.Bytes `json:"authenticator_data"`
	Signature         webauthn.Bytes `json:"signature"`
	UserHandle        webauthn.Bytes `json:"user_handle"`
}

func (a *API) passkeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	ip := a.clientIP(r)
	now := a.Clock.Now()
	if wait, blocked := a.limiter.blocked(ip, now); blocked {
		w.Header().Set("Retry-After", retryAfter(wait))
		writeError(w, http.StatusTooManyRequests, "too_many_attempts", "too many failed login attempts; try again later")
		return
	}
	var req loginFinishRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	actorName := "(passkey)"
	fail := func(reason error) {
		a.Log.Info("passkey login failed", "err", reason, "client_ip", ip)
		a.limiter.fail(ip, now)
		a.audit(r, actorName, "login.failure", "admin", "", map[string]any{"method": "passkey", "error": reason.Error()})
		writeError(w, http.StatusUnauthorized, "invalid_credentials", "passkey login failed")
	}

	cd, err := webauthn.ParseClientData(req.ClientDataJSON, "webauthn.get")
	if err != nil {
		fail(err)
		return
	}
	cer, ok := a.ceremonies.take(cd.Challenge, now)
	if !ok || cer.kind != ceremonyLogin {
		fail(errors.New("unknown or expired challenge"))
		return
	}
	cred, err := a.Store.GetPasskeyByCredentialID(r.Context(), req.ID)
	if errors.Is(err, store.ErrNotFound) {
		fail(errors.New("unknown passkey"))
		return
	}
	if err != nil {
		a.Log.Error("load passkey", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	actorName = cred.Username
	if cred.RPID != cer.rpID {
		fail(errors.New("passkey was registered for " + cred.RPID + ", not " + cer.rpID))
		return
	}
	if err := webauthn.CheckOrigin(cd.Origin, cred.RPID); err != nil {
		fail(err)
		return
	}
	ad, err := webauthn.ParseAuthData(req.AuthenticatorData)
	if err != nil {
		fail(err)
		return
	}
	if err := ad.CheckRP(cred.RPID); err != nil {
		fail(err)
		return
	}
	if len(req.UserHandle) > 0 && !bytes.Equal(req.UserHandle, cred.UserHandle) {
		fail(errors.New("user handle does not match the passkey owner"))
		return
	}
	if err := webauthn.VerifyAssertion(cred.PublicKey, cred.Algorithm, req.AuthenticatorData, req.ClientDataJSON, req.Signature); err != nil {
		fail(err)
		return
	}
	// A counter that does not increase suggests a cloned authenticator.
	// Synced passkeys usually report 0 every time, which is allowed.
	if (ad.SignCount != 0 || cred.SignCount != 0) && ad.SignCount <= cred.SignCount {
		a.Log.Warn("passkey signature counter did not increase; possible cloned authenticator",
			"username", cred.Username, "passkey", cred.Name, "stored", cred.SignCount, "received", ad.SignCount)
		fail(errors.New("signature counter did not increase"))
		return
	}
	if err := a.Store.UsePasskey(r.Context(), cred.ID, cred.SignCount, ad.SignCount, ad.Has(webauthn.FlagBackedUp)); err != nil {
		if errors.Is(err, store.ErrConflict) {
			fail(errors.New("concurrent login with the same passkey"))
			return
		}
		a.Log.Error("update passkey", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	a.limiter.reset(ip)
	a.startSession(w, r, cred.AdminID, cred.Username, map[string]any{"method": "passkey", "passkey": cred.Name})
}

// ---- management --------------------------------------------------------------

func (a *API) listPasskeys(w http.ResponseWriter, r *http.Request, act *actor) {
	if !requirePasswordSession(w, act) {
		return
	}
	list, err := a.Store.ListPasskeys(r.Context(), act.AdminID)
	if err != nil {
		a.Log.Error("list passkeys", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list, "rp_id": a.rpID(r)})
}

func (a *API) deletePasskey(w http.ResponseWriter, r *http.Request, act *actor) {
	if !requirePasswordSession(w, act) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "passkey not found")
		return
	}
	name, err := a.Store.DeletePasskey(r.Context(), act.AdminID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "passkey not found")
		return
	}
	if err != nil {
		a.Log.Error("delete passkey", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	a.audit(r, act.Name, "passkey.delete", "passkey", strconv.FormatInt(id, 10), map[string]any{"name": name})
	w.WriteHeader(http.StatusNoContent)
}

// deleteAdminPasskeys removes every passkey of another admin (e.g. after a
// lost device) and revokes that admin's sessions.
func (a *API) deleteAdminPasskeys(w http.ResponseWriter, r *http.Request, act *actor) {
	id, ok := adminID(w, r)
	if !ok {
		return
	}
	if id == act.AdminID {
		writeError(w, http.StatusBadRequest, "invalid_request", "delete your own passkeys with DELETE /admin/api/passkeys/{id}")
		return
	}
	adm, err := a.Store.GetAdmin(r.Context(), id)
	if err != nil {
		storeErr(w, err, "admin")
		return
	}
	n, err := a.Store.DeleteAdminPasskeys(r.Context(), id)
	if err != nil {
		a.Log.Error("delete admin passkeys", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	a.audit(r, act.Name, "admin.passkeys_delete", "admin", strconv.FormatInt(id, 10), map[string]any{"username": adm.Username, "count": n})
	writeJSON(w, http.StatusOK, map[string]any{"deleted": n})
}
