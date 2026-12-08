package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"llmgw/internal/auth"
	"llmgw/internal/store"
)

// Administrator accounts: any admin may list, add and delete admins and set
// another admin's password. The last remaining admin cannot be deleted, and an
// admin cannot delete their own account (to avoid locking themselves out).
func (a *API) registerAdmins(mux *http.ServeMux) {
	mux.HandleFunc("GET /admin/api/admins", a.protected(a.listAdmins))
	mux.HandleFunc("POST /admin/api/admins", a.protected(a.createAdmin))
	mux.HandleFunc("DELETE /admin/api/admins/{id}", a.protected(a.deleteAdmin))
	mux.HandleFunc("POST /admin/api/admins/{id}/password", a.protected(a.resetAdminPassword))
}

const maxUsernameLen = 64

// validUsername reports whether s is 1-64 characters without spaces or
// control characters.
func validUsername(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > maxUsernameLen {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func adminID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusNotFound, "not_found", "admin not found")
		return 0, false
	}
	return id, true
}

func (a *API) listAdmins(w http.ResponseWriter, r *http.Request, _ *actor) {
	list, err := a.Store.ListAdmins(r.Context())
	if err != nil {
		a.Log.Error("list admins", "err", err)
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": list})
}

type createAdminRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *API) createAdmin(w http.ResponseWriter, r *http.Request, act *actor) {
	var req createAdminRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if !validUsername(req.Username) {
		writeError(w, http.StatusBadRequest, "invalid_request", "username must be 1-64 characters without spaces")
		return
	}
	if len(req.Password) < minPasswordLen {
		writeError(w, http.StatusBadRequest, "invalid_request", "password must be at least 12 characters")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	id, err := a.Store.CreateAdmin(r.Context(), req.Username, hash)
	if err != nil {
		storeErr(w, err, "admin")
		return
	}
	a.audit(r, act.Name, "admin.create", "admin", strconv.FormatInt(id, 10), map[string]any{"username": req.Username})
	adm, err := a.Store.GetAdmin(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": adm.ID, "username": adm.Username})
}

func (a *API) deleteAdmin(w http.ResponseWriter, r *http.Request, act *actor) {
	id, ok := adminID(w, r)
	if !ok {
		return
	}
	if id == act.AdminID {
		writeError(w, http.StatusBadRequest, "invalid_request", "you cannot delete your own account; log in as another admin")
		return
	}
	adm, err := a.Store.GetAdmin(r.Context(), id)
	if err != nil {
		storeErr(w, err, "admin")
		return
	}
	switch err := a.Store.DeleteAdmin(r.Context(), id); {
	case errors.Is(err, store.ErrLastAdmin):
		writeError(w, http.StatusConflict, "last_admin", "the last admin account cannot be deleted")
		return
	case err != nil:
		storeErr(w, err, "admin")
		return
	}
	a.audit(r, act.Name, "admin.delete", "admin", strconv.FormatInt(id, 10), map[string]any{"username": adm.Username})
	w.WriteHeader(http.StatusNoContent)
}

type resetPasswordRequest struct {
	NewPassword string `json:"new_password"`
}

// resetAdminPassword sets another admin's password and revokes all of that
// admin's sessions. Admins change their own password with POST /password.
func (a *API) resetAdminPassword(w http.ResponseWriter, r *http.Request, act *actor) {
	id, ok := adminID(w, r)
	if !ok {
		return
	}
	if id == act.AdminID {
		writeError(w, http.StatusBadRequest, "invalid_request", "use POST /admin/api/password to change your own password")
		return
	}
	var req resetPasswordRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.NewPassword) < minPasswordLen {
		writeError(w, http.StatusBadRequest, "invalid_request", "new_password must be at least 12 characters")
		return
	}
	adm, err := a.Store.GetAdmin(r.Context(), id)
	if err != nil {
		storeErr(w, err, "admin")
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	if err := a.Store.SetAdminPassword(r.Context(), adm.ID, hash, ""); err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	a.audit(r, act.Name, "admin.password_reset", "admin", strconv.FormatInt(id, 10), map[string]any{"username": adm.Username})
	w.WriteHeader(http.StatusNoContent)
}
