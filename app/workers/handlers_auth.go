package workers

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"mailcare/app/models"
	"mailcare/app/modules"
)

// handleHealth is the liveness endpoint; it also exposes the build version.
func (c *core) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": modules.AppVersion})
}

// handleSetupStatus tells the SPA whether the first administrator must be
// created.
func (c *core) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := models.CountUsers(c.db)
	if err != nil {
		writeInternalError(w, "failed to count users", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"needs_setup": n == 0})
}

// setSessionCookie issues a fresh session cookie. remember = true gives a
// persistent cookie (Max-Age = cookie_ttl_hours) with a sliding expiry;
// remember = false gives a browser-session cookie (no Max-Age) that expires
// after SessionCookieTTLHours and is never refreshed.
func (c *core) setSessionCookie(w http.ResponseWriter, u *models.User, remember bool) {
	ttlHours := modules.SessionCookieTTLHours
	if remember {
		ttlHours = c.cookieTTLHours
	}
	expiry := time.Now().Add(time.Duration(ttlHours) * time.Hour)
	val, err := modules.IssueSessionCookie(c.key, u, expiry, remember)
	if err != nil {
		slog.Error(fmt.Sprintf("failed to issue a session cookie: %v", err))
		return
	}
	ck := &http.Cookie{Name: modules.CookieName, Value: val, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode}
	if remember {
		ck.MaxAge = c.cookieTTLHours * 3600
	}
	http.SetCookie(w, ck)
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: modules.CookieName, Value: "", Path: "/", HttpOnly: true, MaxAge: -1})
}

// handleSetup creates the first administrator (only while no user exists)
// and signs them in. The handler runs under setupMu and re-checks the user
// count inside the lock, so concurrent first requests create exactly one
// administrator; the others are refused like any later setup attempt.
func (c *core) handleSetup(w http.ResponseWriter, r *http.Request) {
	c.setupMu.Lock()
	defer c.setupMu.Unlock()
	n, err := models.CountUsers(c.db)
	if err != nil {
		writeInternalError(w, "failed to count users", err)
		return
	}
	if n > 0 {
		writeError(w, http.StatusForbidden, "result.session.setupDone")
		return
	}
	var body struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Email       string `json:"email"`
		Language    string `json:"language"`
		Timezone    string `json:"timezone"`
		Theme       string `json:"theme"`
		Password    string `json:"password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	u, err := modules.CreateUserFrom(c.db, modules.NewUser{Username: body.Username, DisplayName: body.DisplayName, Email: body.Email,
		Language: body.Language, Timezone: body.Timezone, Theme: body.Theme, Password: body.Password, Role: modules.RoleAdmin})
	if err != nil {
		writeErrorMessage(w, r, err)
		return
	}
	_ = models.TouchUserLogin(c.db, u.ID)
	c.setSessionCookie(w, u, false)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "user": toUserDTO(u)})
}

// clientIP returns the address the request came from, without the port
// (the TCP peer; forwarding headers are not trusted).
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// handleLogin signs in with username + password (JSON body only); the
// username field also accepts the user's mail address (AuthenticateUser).
// remember = true opens a persistent session (see setSessionCookie). Tokens
// are not accepted here: they are reserved for the future API. Failed
// attempts are counted per client and login name as typed (LoginLimiter): a
// wrong password is answered 401 as usual, and while the wait that follows
// repeated failures is in force every attempt is refused with 429 before the
// password is checked. Failures and refusals are logged with the client
// address and the login name.
func (c *core) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Remember bool   `json:"remember"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	body.Username = strings.TrimSpace(body.Username)
	if body.Username == "" || body.Password == "" {
		writeError(w, http.StatusBadRequest, "result.session.loginFailed")
		return
	}
	ip := clientIP(r)
	if wait, blocked := c.logins.Blocked(ip, body.Username); blocked {
		slog.Warn(fmt.Sprintf("login refused for %q from %s: too many failed attempts (retry after %s)", body.Username, ip, wait.Round(time.Second)))
		writeTooManyLogins(w, wait)
		return
	}
	u, err := modules.AuthenticateUser(c.db, body.Username, body.Password)
	if errors.Is(err, modules.ErrInvalidCredentials) {
		if wait := c.logins.Fail(ip, body.Username); wait > 0 {
			slog.Warn(fmt.Sprintf("login failed for %q from %s: invalid credentials (further attempts refused for %s)", body.Username, ip, wait))
		} else {
			slog.Warn(fmt.Sprintf("login failed for %q from %s: invalid credentials", body.Username, ip))
		}
		writeError(w, http.StatusUnauthorized, "result.session.loginFailed")
		return
	}
	if err != nil {
		writeInternalError(w, "login failed", err)
		return
	}
	c.logins.Reset(ip, body.Username)
	_ = models.TouchUserLogin(c.db, u.ID)
	c.setSessionCookie(w, u, body.Remember)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": toUserDTO(u)})
}

// writeTooManyLogins answers 429 with the wait in Retry-After (seconds,
// rounded up) and in the message.
func writeTooManyLogins(w http.ResponseWriter, wait time.Duration) {
	seconds := int(math.Ceil(wait.Seconds()))
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeJSON(w, http.StatusTooManyRequests, apiMessage{Key: "result.session.tooManyAttempts", Params: map[string]any{"seconds": seconds}})
}

// handleLogout clears the session cookie.
func (c *core) handleLogout(w http.ResponseWriter, r *http.Request) {
	clearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleCurrentUser returns the signed-in user.
func (c *core) handleCurrentUser(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"user": toUserDTO(userFrom(r)), "version": modules.AppVersion})
}

// handleChangeCurrentUserPassword changes the password of the caller and re-issues the
// session cookie (the old sessions become invalid).
func (c *core) handleChangeCurrentUserPassword(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if !modules.VerifyPassword(u, body.CurrentPassword) {
		writeError(w, http.StatusBadRequest, "validation.user.currentPasswordWrong")
		return
	}
	// Read the session mode before the change invalidates the cookie.
	remember := c.sessionRemember(r)
	if err := modules.ChangePassword(c.db, u.ID, body.NewPassword); err != nil {
		writeErrorMessage(w, r, err)
		return
	}
	fresh, err := models.GetUserByID(c.db, u.ID)
	if err != nil && err != sql.ErrNoRows {
		writeInternalError(w, "failed to reload user", err)
		return
	}
	if fresh != nil {
		c.setSessionCookie(w, fresh, remember)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// sessionRemember reports whether the caller's current session is a
// remembered one (true when the cookie cannot be read).
func (c *core) sessionRemember(r *http.Request) bool {
	sess, err := modules.ValidateSessionCookie(c.db, c.key, cookieValue(r))
	if err != nil {
		return true
	}
	return sess.Remember
}

// handleChangeCurrentUserProfile changes the profile of the caller: display name,
// notification address, language, timezone and theme. Absent fields are
// left unchanged; an empty display name falls back to the username (as on
// creation); an empty email clears the address; an empty preference
// restores its default.
func (c *core) handleChangeCurrentUserProfile(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var body struct {
		DisplayName *string `json:"display_name"`
		Email       *string `json:"email"`
		Language    *string `json:"language"`
		Timezone    *string `json:"timezone"`
		Theme       *string `json:"theme"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	in := modules.ProfileInput{DisplayName: body.DisplayName, Email: body.Email, Language: body.Language, Timezone: body.Timezone, Theme: body.Theme}
	if err := modules.UpdateProfile(c.db, u, in); err != nil {
		writeErrorMessage(w, r, err)
		return
	}
	fresh, err := models.GetUserByID(c.db, u.ID)
	if err != nil {
		writeInternalError(w, "failed to reload user", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": toUserDTO(fresh)})
}
