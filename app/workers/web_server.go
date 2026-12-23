package workers

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"mailcare/app/modules"
)

func init() {
	// Extensions the Go built-in MIME table does not know. The OS table is not
	// always available (e.g. minimal containers), so register them explicitly.
	_ = mime.AddExtensionType(".webmanifest", "application/manifest+json")
	_ = mime.AddExtensionType(".ico", "image/x-icon")
	_ = mime.AddExtensionType(".woff2", "font/woff2")
}

// webHandler builds the server's handler: the cookie-authenticated internal
// API, the login endpoints, the loopback-only control endpoints and the SPA.
// The user role reads everything it may see and writes only the password and
// profile of the caller and the state of alert groups; every other write
// needs an administrator.
func (c *core) webHandler() http.Handler {
	mux := http.NewServeMux()

	// Unauthenticated.
	mux.HandleFunc("GET /api/v1/health", c.handleHealth)
	mux.HandleFunc("GET /api/v1/setup", c.handleSetupStatus)
	mux.HandleFunc("POST /web/setup", c.handleSetup)
	mux.HandleFunc("POST /web/login", c.handleLogin)
	mux.HandleFunc("POST /web/logout", c.handleLogout)

	// Account.
	mux.HandleFunc("GET /api/v1/me", c.handleCurrentUser)
	mux.HandleFunc("PUT /api/v1/me/password", c.handleChangeCurrentUserPassword)
	mux.HandleFunc("PUT /api/v1/me/profile", c.handleChangeCurrentUserProfile)

	// Dashboard.
	mux.HandleFunc("GET /api/v1/dashboard", c.handleDashboard)

	// Mailboxes.
	mux.HandleFunc("GET /api/v1/mailboxes", c.handleListMailboxes)
	mux.HandleFunc("POST /api/v1/mailboxes", c.requireAdmin(c.handleCreateMailbox))
	mux.HandleFunc("POST /api/v1/mailboxes/test", c.requireAdmin(c.handleTestMailbox))
	mux.HandleFunc("POST /api/v1/mailboxes/probe-test", c.requireAdmin(c.handleTestMailboxProbe))
	mux.HandleFunc("GET /api/v1/mailboxes/{id}", c.handleGetMailbox)
	mux.HandleFunc("PUT /api/v1/mailboxes/{id}", c.requireAdmin(c.handleUpdateMailbox))
	mux.HandleFunc("DELETE /api/v1/mailboxes/{id}", c.requireAdmin(c.handleDeleteMailbox))
	mux.HandleFunc("POST /api/v1/mailboxes/{id}/sync", c.requireAdmin(c.handleSyncMailbox))

	// Bounce groups (alerts).
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/groups", c.handleListGroups)
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/groups/{key}", c.handleGetGroup)
	mux.HandleFunc("PUT /api/v1/mailboxes/{id}/groups/{key}/state", c.handleSetGroupState)
	mux.HandleFunc("POST /api/v1/mailboxes/{id}/groups/{key}/analyze", c.requireAdmin(c.handleAnalyzeGroup))
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/groups/{key}/report", c.handleGroupReport)
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/groups/{key}/export", c.handleExportGroup)

	// Messages.
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/messages", c.handleListMessages)
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/messages/{key}", c.handleGetMessage)
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/messages/{key}/html/{n}", c.handleMessageHTML)
	mux.HandleFunc("GET /api/v1/mailboxes/{id}/messages/{key}/raw", c.handleMessageRaw)

	// Jobs.
	mux.HandleFunc("GET /api/v1/jobs", c.requireAdmin(c.handleListJobs))
	mux.HandleFunc("POST /api/v1/jobs", c.requireAdmin(c.handleCreateJob))
	mux.HandleFunc("GET /api/v1/jobs/{id}", c.requireAdmin(c.handleGetJob))
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", c.requireAdmin(c.handleCancelJob))

	// Settings.
	mux.HandleFunc("GET /api/v1/settings", c.handleGetSettings)
	mux.HandleFunc("PUT /api/v1/settings", c.requireAdmin(c.handleUpdateSettings))
	mux.HandleFunc("POST /api/v1/settings/agent-models", c.requireAdmin(c.handleRefreshAgentModels))
	mux.HandleFunc("GET /api/v1/settings/notifications", c.requireAdmin(c.handleGetNotificationSettings))
	mux.HandleFunc("PUT /api/v1/settings/notifications", c.requireAdmin(c.handleUpdateNotificationSettings))
	mux.HandleFunc("POST /api/v1/notifications/test", c.requireAdmin(c.handleTestNotification))
	mux.HandleFunc("POST /api/v1/notifications/send", c.requireAdmin(c.handleSendNotification))

	// Delivery probe.
	mux.HandleFunc("GET /api/v1/settings/probe", c.requireAdmin(c.handleGetProbeSettings))
	mux.HandleFunc("PUT /api/v1/settings/probe", c.requireAdmin(c.handleUpdateProbeSettings))
	mux.HandleFunc("POST /api/v1/settings/probe/test", c.requireAdmin(c.handleTestProbeSettings))
	mux.HandleFunc("GET /api/v1/probes", c.handleListProbes)
	mux.HandleFunc("PUT /api/v1/probes/{id}/resolve", c.handleResolveProbe)
	mux.HandleFunc("POST /api/v1/probes/send", c.requireAdmin(c.handleSendProbes))
	mux.HandleFunc("POST /api/v1/probes/check", c.requireAdmin(c.handleCheckProbes))

	// Users (admin only).
	mux.HandleFunc("GET /api/v1/users", c.requireAdmin(c.handleListUsers))
	mux.HandleFunc("POST /api/v1/users", c.requireAdmin(c.handleCreateUser))
	mux.HandleFunc("PUT /api/v1/users/{id}", c.requireAdmin(c.handleUpdateUser))
	mux.HandleFunc("PUT /api/v1/users/{id}/password", c.requireAdmin(c.handleSetUserPassword))
	mux.HandleFunc("DELETE /api/v1/users/{id}", c.requireAdmin(c.handleDeleteUser))

	// Tokens (admin only; reserved for the future API, not used for login).
	mux.HandleFunc("GET /api/v1/tokens", c.requireAdmin(c.handleListTokens))
	mux.HandleFunc("POST /api/v1/tokens", c.requireAdmin(c.handleCreateToken))
	mux.HandleFunc("DELETE /api/v1/tokens/{identifier}", c.requireAdmin(c.handleDeleteToken))

	// Control plane (loopback only, no cookie).
	mux.HandleFunc("POST /control/shutdown", c.handleControlShutdown)
	mux.HandleFunc("GET /control/status", c.handleControlStatus)
	mux.HandleFunc("POST /control/jobs", c.handleControlCreateJob)
	mux.HandleFunc("GET /control/jobs/{id}", c.handleControlGetJob)

	// Unknown API paths answer JSON, not the SPA shell.
	mux.HandleFunc("/api/v1/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "system.notFound")
	})
	mux.HandleFunc("/web/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "system.notFound")
	})
	mux.HandleFunc("/control/", func(w http.ResponseWriter, r *http.Request) {
		writeControlError(w, http.StatusNotFound, "not found")
	})

	// SPA + static assets fallback.
	mux.HandleFunc("/", c.serveSPA)

	return c.webMiddleware(mux)
}

// isLoopbackRequest reports whether the client address is 127.0.0.1 or ::1.
func isLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isForwarded reports whether a request names a proxy (forwarding headers):
// the control endpoints serve the local CLI only, never through a proxy on
// the same host (which reaches them over loopback too).
func isForwarded(r *http.Request) bool {
	for _, name := range []string{"X-Forwarded-For", "Forwarded", "X-Real-Ip", "Via"} {
		if _, ok := r.Header[http.CanonicalHeaderKey(name)]; ok {
			return true
		}
	}
	return false
}

// validControlToken reports whether a control request carries the control
// token of this server (constant-time comparison; an empty token never
// matches).
func (c *core) validControlToken(r *http.Request) bool {
	got := r.Header.Get(modules.ControlTokenHeader)
	return c.controlToken != "" && got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(c.controlToken)) == 1
}

// isPublicAPIPath lists the /api/v1 paths that need no session.
func isPublicAPIPath(p string) bool {
	return p == "/api/v1/health" || p == "/api/v1/setup"
}

// isStateChanging reports whether a request to the API, the login endpoints
// or the control endpoints can change state: every method but GET, HEAD and
// OPTIONS.
func isStateChanging(r *http.Request) bool {
	p := r.URL.Path
	if !strings.HasPrefix(p, "/api/v1/") && !strings.HasPrefix(p, "/web/") && !strings.HasPrefix(p, "/control/") {
		return false
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// isJSONContentType reports whether the Content-Type names application/json
// (parameters such as charset are allowed).
func isJSONContentType(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && mediaType == "application/json"
}

// normalizeHostPort lower-cases a host[:port] and drops an explicit default
// port (80 for http, 443 for https, or either when the scheme is unknown) so
// that "example.com", "example.com:443" and "EXAMPLE.com" compare equal.
func normalizeHostPort(hostPort, scheme string) string {
	hostPort = strings.ToLower(strings.TrimSpace(hostPort))
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		return hostPort
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	switch {
	case port == "80" && (scheme == "http" || scheme == ""),
		port == "443" && (scheme == "https" || scheme == ""):
		return host
	}
	return host + ":" + port
}

// sameOrigin reports whether the Origin header names the host the request
// was sent to (the scheme is not compared: a reverse proxy may terminate TLS
// in front of the server, in which case the browser's origin is https while
// the server sees http). "null" and unparsable origins never match.
func sameOrigin(origin, host string) bool {
	u, err := url.Parse(strings.TrimSpace(origin))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return normalizeHostPort(u.Host, u.Scheme) == normalizeHostPort(host, "")
}

// checkStateChangingRequest applies the cross-site request forgery defence
// to a state-changing request: the body must be declared as JSON (415
// otherwise; an HTML form cannot send that type), and the request must come
// from the same origin: an Origin header must name the request host, and
// without one the Sec-Fetch-Site header, when present, must not say
// cross-site or same-site (403 otherwise). It returns false after answering.
func checkStateChangingRequest(w http.ResponseWriter, r *http.Request) bool {
	// refuse answers in the error shape of the path: English text for the
	// control endpoints (the CLI), a message key of the language files for
	// the Web API.
	refuse := func(status int, code, msg string) bool {
		if strings.HasPrefix(r.URL.Path, "/control/") {
			writeControlError(w, status, msg)
		} else {
			writeError(w, status, code)
		}
		return false
	}
	if !isJSONContentType(r.Header.Get("Content-Type")) {
		return refuse(http.StatusUnsupportedMediaType, "system.invalidRequest", "Content-Type must be application/json")
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if !sameOrigin(origin, r.Host) {
			return refuse(http.StatusForbidden, "system.forbidden", "cross-origin request refused")
		}
	} else {
		switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
		case "cross-site", "same-site":
			return refuse(http.StatusForbidden, "system.forbidden", "cross-site request refused")
		}
	}
	return true
}

// setSecurityHeaders adds the response headers every reply carries: no MIME
// sniffing, no framing (the message HTML endpoint, which the SPA shows in a
// sandboxed iframe of the same origin, allows same-origin framing instead)
// and no Referer leakage.
func setSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	if isMessageHTMLPath(r.URL.Path) {
		h.Set("X-Frame-Options", "SAMEORIGIN")
	} else {
		h.Set("X-Frame-Options", "DENY")
	}
	h.Set("Referrer-Policy", "no-referrer")
}

// isMessageHTMLPath matches GET /api/v1/mailboxes/{id}/messages/{key}/html/{n}.
func isMessageHTMLPath(p string) bool {
	if !strings.HasPrefix(p, "/api/v1/mailboxes/") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(p, "/api/v1/mailboxes/"), "/")
	return len(parts) == 5 && parts[1] == "messages" && parts[3] == "html"
}

// webMiddleware sets the defensive response headers, refuses cross-site and
// non-JSON state-changing requests, restricts /control/* to loopback clients
// that come through no proxy and carry the control token
// and enforces cookie authentication on /api/v1/* (except health and setup).
// Other paths (SPA, login, logout, setup) pass through unauthenticated.
func (c *core) webMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setSecurityHeaders(w, r)
		if isStateChanging(r) && !checkStateChangingRequest(w, r) {
			return
		}
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/control/"):
			switch {
			case !isLoopbackRequest(r):
				writeControlError(w, http.StatusForbidden, "forbidden")
			case isForwarded(r):
				writeControlError(w, http.StatusForbidden, "forwarded requests are refused")
			case !c.validControlToken(r):
				c.writeControlTokenRefused(w)
			default:
				next.ServeHTTP(w, r)
			}
		case strings.HasPrefix(p, "/api/v1/") && !isPublicAPIPath(p):
			sess, err := modules.ValidateSessionCookie(c.db, c.key, cookieValue(r))
			if err != nil {
				// 401 strictly means "this session is invalid; log in again".
				// An internal failure (e.g. a transient DB error) says nothing
				// about the session, so answer 503 instead: the SPA keeps the
				// session and retries rather than showing the login screen.
				if errors.Is(err, modules.ErrSessionInvalid) {
					writeError(w, http.StatusUnauthorized, "system.unauthorized")
				} else {
					slog.Warn(fmt.Sprintf("session validation failed transiently: %v", err))
					writeError(w, http.StatusServiceUnavailable, "system.unavailable")
				}
				return
			}
			// Sliding expiry for remembered sessions only, throttled: re-issue
			// the cookie at most once per SessionRefreshInterval. It was
			// issued at expiry - cookie TTL. A browser-session cookie keeps
			// its fixed expiry.
			issued := sess.Expiry.Add(-time.Duration(c.cookieTTLHours) * time.Hour)
			if sess.Remember && time.Since(issued) >= modules.SessionRefreshInterval {
				c.setSessionCookie(w, sess.User, true)
			}
			next.ServeHTTP(w, withUser(r, sess.User))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// requireAdmin wraps a handler so that only administrators reach it.
func (c *core) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := userFrom(r)
		if u == nil {
			writeError(w, http.StatusUnauthorized, "system.unauthorized")
			return
		}
		if u.Role != modules.RoleAdmin {
			writeError(w, http.StatusForbidden, "system.forbidden")
			return
		}
		next(w, r)
	}
}

// cookieValue reads the raw session cookie value.
func cookieValue(r *http.Request) string {
	if ck, err := r.Cookie(modules.CookieName); err == nil {
		return ck.Value
	}
	return ""
}

// serveSPA serves the embedded SPA, falling back to index.html for unknown
// client-side routes.
func (c *core) serveSPA(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if p == "" {
		p = "index.html"
	}
	data, err := fs.ReadFile(c.spaFS, p)
	if err != nil {
		p = "index.html"
		data, err = fs.ReadFile(c.spaFS, p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	ctype := mime.TypeByExtension(path.Ext(p))
	switch path.Ext(p) {
	case ".webmanifest":
		ctype = "application/manifest+json"
	case ".ico":
		ctype = "image/x-icon"
	}
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	http.ServeContent(w, r, p, time.Time{}, strings.NewReader(string(data)))
}

// readPage reads the paging of a list request: page (from 1) and per_page
// (from 1 to maxPerPage, defaultPerPage when absent). Any page whose
// offset fits an int is accepted, so every row is reachable; ok is false
// for an invalid value.
func readPage(q url.Values, defaultPerPage, maxPerPage int) (page, perPage int, ok bool) {
	page, perPage = 1, defaultPerPage
	if s := q.Get("per_page"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxPerPage {
			return 0, 0, false
		}
		perPage = n
	}
	if s := q.Get("page"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n-1 > math.MaxInt/perPage {
			return 0, 0, false
		}
		page = n
	}
	return page, perPage, true
}
