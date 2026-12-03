package workers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"mailcare/app/models"
	"mailcare/app/modules"
	"mailcare/app/modules/mailengine"
	"mailcare/app/modules/wording"
)

func init() {
	// Register the server entry point so the CLI (modules) can start it.
	modules.StartServer = startServer
}

// ctxKey is the type for request-context keys.
type ctxKey int

const userCtxKey ctxKey = 0

// core holds the shared state of the Web server.
type core struct {
	db             *sql.DB
	spaFS          fs.FS
	key            []byte
	startTime      time.Time
	webListen      string
	webPort        int
	cookieTTLHours int
	dataDir        string
	mailsRoot      string
	agentRoot      string

	jm    *modules.JobManager
	sched *modules.Scheduler

	// setupMu serializes handleSetup so that concurrent first requests
	// cannot each create an administrator.
	setupMu sync.Mutex
	// logins throttles failed logins per client and username.
	logins *modules.LoginLimiter

	srv          *http.Server
	shutdownOnce sync.Once
	// cancelBase ends the context of every request (BaseContext of srv)
	// when the shutdown begins.
	cancelBase context.CancelFunc

	// controlToken is the token every control request must carry (fresh at
	// every start; startServer writes it to the data directory for the CLI).
	controlToken string
}

// newCore assembles a core over an open database. The job manager is created
// but not started; startServer starts it together with the scheduler.
func newCore(db *sql.DB, key []byte, spaFS fs.FS, dataDir, webListen string, webPort int) *core {
	token, err := modules.NewControlToken()
	if err != nil {
		// No random source: the control endpoints stay closed (an empty
		// token never matches).
		slog.Error(fmt.Sprintf("failed to create the control token: %v", err))
	}
	c := &core{
		db: db, key: key, spaFS: spaFS, startTime: time.Now(), controlToken: token,
		webListen: webListen, webPort: webPort,
		cookieTTLHours: modules.ResolveCookieTTLHours(db),
		dataDir:        dataDir,
		logins:         modules.NewLoginLimiter(),
	}
	c.mailsRoot = dataDir + string(os.PathSeparator) + modules.MailsDirName
	c.agentRoot = dataDir + string(os.PathSeparator) + modules.AgentDirName
	c.jm = modules.NewJobManager(db, key, c.mailsRoot, c.agentRoot, modules.EmbeddedFS)
	c.sched = modules.NewScheduler(db, c.jm)
	return c
}

// needsLoopbackListener reports whether addr is a specific interface IP that
// does not itself cover loopback, and therefore needs a separate 127.0.0.1
// listener added alongside it. Addresses that already reach loopback --
// "" / 0.0.0.0 / 127.0.0.1 / localhost -- do not (a second 127.0.0.1 bind would
// collide, since 0.0.0.0 already includes it).
func needsLoopbackListener(addr string) bool {
	switch addr {
	case "", "0.0.0.0", "127.0.0.1", "localhost", "::", "::1", "[::]", "[::1]":
		return false
	default:
		return true
	}
}

// listenWithLoopback opens the listener for addr:port and, when addr is a
// specific interface IP (e.g. 192.168.1.5), an additional listener on
// 127.0.0.1:port (different IP, so no conflict). The extra loopback listener
// keeps the control endpoints -- which service stop / status and the CLI job
// submission rely on -- reachable even when the server is bound to a single
// external interface.
func listenWithLoopback(addr string, port int) ([]net.Listener, error) {
	main, err := net.Listen("tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	if !needsLoopbackListener(addr) {
		return []net.Listener{main}, nil
	}
	loop, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		main.Close()
		return nil, err
	}
	return []net.Listener{main, loop}, nil
}

func startServer(webListen string, webPort int, workers int, checkTimes []string, mailKeepDays int) error {
	dataDir, err := modules.EnsureDataDir()
	if err != nil {
		return fmt.Errorf("failed to create data directory: %w", err)
	}
	// One server per data directory, for the whole lifetime of this one:
	// a second start stops here, before it touches the database or the
	// control token of the running server.
	release, err := modules.AcquireServerLock(dataDir)
	if err != nil {
		return err
	}
	defer release()
	modules.LogMigrations = true
	db, err := modules.OpenDB("")
	if err != nil {
		return fmt.Errorf("failed to open database: %w", err)
	}
	defer db.Close()
	key, err := modules.LoadSecretKey(db)
	if err != nil {
		return err
	}

	// Resolve settings for this run: explicit arg > saved setting > default,
	// then persist only the values that differ from the code default.
	webListen = modules.ResolveWebListen(db, webListen)
	webPort = modules.ResolveWebPort(db, webPort)
	modules.SaveServerSettings(db, webListen, webPort)
	if workers > 0 {
		if err := modules.SaveWorkers(db, workers); err != nil {
			slog.Error(fmt.Sprintf("failed to persist workers: %v", err))
		}
	}
	if checkTimes != nil {
		if err := modules.SaveCheckTimes(db, checkTimes); err != nil {
			slog.Error(fmt.Sprintf("failed to persist check_times: %v", err))
		}
	}
	if mailKeepDays > 0 {
		if err := modules.SaveMailKeepDays(db, mailKeepDays); err != nil {
			slog.Error(fmt.Sprintf("failed to persist mail_keep_days: %v", err))
		}
	}

	spaFS, err := fs.Sub(modules.FrontendFS, "frontend/dist")
	if err != nil {
		return fmt.Errorf("failed to load embedded frontend: %w", err)
	}
	c := newCore(db, key, spaFS, dataDir, webListen, webPort)
	if err := os.MkdirAll(c.mailsRoot, 0o700); err != nil {
		return fmt.Errorf("failed to create the mails directory: %w", err)
	}
	modules.ResetStaleJobs(db, c.mailsRoot)
	if c.controlToken == "" {
		return errors.New("failed to create the control token")
	}
	// Ensure a default token exists. Deleting the default never promotes
	// another token: on the next start an existing "default" token is made
	// the default, otherwise a new one is created.
	tok, promoted, err := modules.EnsureDefaultToken(db)
	switch {
	case err != nil:
		return fmt.Errorf("failed to ensure the default token: %w", err)
	case promoted:
		slog.Info(fmt.Sprintf("Default token set to %q", modules.DefaultTokenIdentifier))
	case tok != nil:
		slog.Info(fmt.Sprintf("Created default token: %s", tok.Token))
	}

	// The context of every request ends when the shutdown begins.
	baseCtx, cancelBase := context.WithCancel(context.Background())
	c.cancelBase = cancelBase
	c.srv = newHTTPServer(c.webHandler(), baseCtx)
	listeners, err := listenWithLoopback(webListen, webPort)
	if err != nil {
		return fmt.Errorf("failed to listen on port %d: %w", webPort, err)
	}
	// The control token is written only once this server listens (a start
	// that fails before never replaces the token of a running server; the
	// server lock keeps a second server of this data directory out). A
	// signal ends a wait for the file (fileinuse on Windows).
	tokenCtx, stopTokenWait := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	err = modules.WriteControlToken(tokenCtx, dataDir, webPort, c.controlToken)
	stopTokenWait()
	if err != nil {
		for _, ln := range listeners {
			ln.Close()
		}
		return fmt.Errorf("failed to write the control token: %w", err)
	}
	defer modules.RemoveControlToken(dataDir, c.controlToken)

	c.jm.Start()
	c.sched.Start()

	// The first signal shuts down; a second one exits at once (without
	// waiting for the jobs and the requests in flight).
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		<-sigCh
		go c.shutdown()
		<-sigCh
		slog.Warn("Second signal: exiting at once")
		os.Exit(modules.ExitGeneral)
	}()

	if n, _ := models.CountUsers(db); n == 0 {
		slog.Info(fmt.Sprintf("No users yet: open the Web UI to create the first administrator, or run: %s user create --username <name> --role admin", modules.AppName))
	}
	slog.Info(fmt.Sprintf("%s %s listening on %s:%d (data: %s)", modules.AppName, modules.AppVersion, webListen, webPort, dataDir))
	if warning := modules.DataDirPermissionWarning(dataDir); warning != "" {
		slog.Warn(fmt.Sprintf("warning: %s", warning))
	}
	if len(listeners) > 1 {
		slog.Info(fmt.Sprintf("also listening on 127.0.0.1:%d for local control", webPort))
	}
	if times := modules.ResolveCheckTimes(db); len(times) > 0 {
		slog.Info(fmt.Sprintf("check times: %s", modules.FormatCheckTimes(times)))
	} else {
		slog.Info("check times: none (automatic checks are disabled)")
	}
	slog.Info(fmt.Sprintf("workers: %d", c.jm.Workers()))
	slog.Info(fmt.Sprintf("mail retention: %d days", modules.ResolveMailKeepDays(db)))

	return c.serve(listeners)
}

// serve serves the listeners until the server shuts down and returns once
// the shutdown has finished, that is once the requests in flight have ended
// (Serve itself returns as soon as the shutdown starts). A failing listener
// shuts the server down too and its error is returned.
func (c *core) serve(listeners []net.Listener) error {
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	for _, ln := range listeners {
		wg.Add(1)
		go func(ln net.Listener) {
			defer wg.Done()
			if serr := c.srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
				select {
				case errCh <- fmt.Errorf("server error: %w", serr):
				default:
				}
				c.shutdown()
			}
		}(ln)
	}
	wg.Wait()
	c.shutdown() // waits for a shutdown in progress to finish
	select {
	case err := <-errCh:
		return err
	default:
		return nil
	}
}

// shutdown stops the server: first the scheduler and the job manager (the
// running jobs are canceled and waited for), then the HTTP server: the
// context of every request in flight ends, no new connection is taken and
// the requests in flight are waited for (each read or write of a client
// that stopped still ends at its timeout). Safe to call multiple times
// (signal handler and control endpoint may both trigger it); every call
// returns once the shutdown has finished.
func (c *core) shutdown() {
	c.shutdownOnce.Do(func() {
		slog.Info("Shutting down...")
		if c.sched != nil {
			c.sched.Stop()
		}
		if c.jm != nil {
			c.jm.Stop()
		}
		if c.cancelBase != nil {
			c.cancelBase()
		}
		if c.srv != nil {
			_ = c.srv.Shutdown(context.Background())
		}
	})
}

// newHTTPServer builds the HTTP server of MailCare with baseCtx as the
// context of every request. MailCare cuts no connection that is still
// communicating: no time and no size limit on a request or a response (a
// reverse proxy in front protects against slow or hostile clients over a
// network). The errors net/http reports itself (a failed accept, a panic in
// a handler) go to the default slog logger as Warn records.
func newHTTPServer(h http.Handler, baseCtx context.Context) *http.Server {
	return &http.Server{
		Handler:     h,
		BaseContext: func(net.Listener) context.Context { return baseCtx },
		ErrorLog:    slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}
}

// userFrom returns the authenticated user attached by the auth middleware.
func userFrom(r *http.Request) *models.User {
	if u, ok := r.Context().Value(userCtxKey).(*models.User); ok {
		return u
	}
	return nil
}

// withUser returns a copy of r with the user attached to its context.
func withUser(r *http.Request, u *models.User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), userCtxKey, u))
}

// --- Response / request helpers ---

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// apiMessage is the shape of a message in the Web API: {"key": ...,
// "params": {...}}. Key is a full key of the Web UI's language files and
// Params the values its wording needs; the API carries no English
// text (the Web UI words every message for its users in their language).
// The control endpoints used by the CLI answer English text instead
// (writeControlError).
type apiMessage struct {
	Key    string         `json:"key"`
	Params map[string]any `json:"params,omitempty"`
}

// writeError answers an error with a message without parameters.
func writeError(w http.ResponseWriter, status int, key string) {
	writeJSON(w, status, apiMessage{Key: key})
}

// writeErrorMessage answers err: a message (package wording) with its key
// and parameters, 404 for system.notFound, 409 for result.mailbox.busy and 400 otherwise;
// any other error is logged with the request and answered as internal.
func writeErrorMessage(w http.ResponseWriter, r *http.Request, err error) {
	m, ok := wording.As(err)
	if !ok {
		writeInternalError(w, r.Method+" "+r.URL.Path, err)
		return
	}
	status := http.StatusBadRequest
	switch m.Key {
	case "system.notFound":
		status = http.StatusNotFound
	case "result.mailbox.busy", "result.probe.notOpen":
		status = http.StatusConflict
	}
	writeJSON(w, status, apiMessage{Key: m.Key, Params: m.Params})
}

// writeInternalError logs the cause and answers 500.
func writeInternalError(w http.ResponseWriter, what string, err error) {
	slog.Error(fmt.Sprintf("%s: %v", what, err))
	writeError(w, http.StatusInternalServerError, "system.internal")
}

// writeControlError writes the error shape of the control endpoints,
// {"error": msg}: English text the CLI prints as it is.
func writeControlError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeControlTokenRefused answers a control request without the right
// token: 403 with the id of the data directory served (modules.DataDirID,
// no secret), so the CLI of this data directory can tell that it must not
// work on the data itself.
func (c *core) writeControlTokenRefused(w http.ResponseWriter) {
	writeJSON(w, http.StatusForbidden, map[string]string{"error": modules.ControlTokenRefused, "data_dir_id": modules.DataDirID(c.dataDir)})
}

// decodeJSON reads a JSON body into v. It returns false (after answering
// 400) when the body is not valid JSON.
func decodeJSON(w http.ResponseWriter, r *http.Request, v interface{}) bool {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "system.invalidRequest")
		return false
	}
	return true
}

// pathID parses the {name} path value as a positive integer.
func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "system.invalidRequest")
		return 0, false
	}
	return id, true
}

// mailboxFromPath loads the mailbox named by {id}, answering 404 when absent.
func (c *core) mailboxFromPath(w http.ResponseWriter, r *http.Request) (*models.Mailbox, bool) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return nil, false
	}
	mb, err := models.GetMailboxByID(c.db, id)
	if err == sql.ErrNoRows {
		writeError(w, http.StatusNotFound, "system.notFound")
		return nil, false
	}
	if err != nil {
		writeInternalError(w, "failed to load mailbox", err)
		return nil, false
	}
	return mb, true
}

// openIndex opens the per-mailbox index of a mailbox for one request.
func (c *core) openIndex(r *http.Request, mb *models.Mailbox) (*sql.DB, error) {
	return mailengine.OpenIndex(r.Context(), c.mailsRoot, mb.Address, nil)
}

// mailboxAddresses maps mailbox ids to addresses (for job DTOs).
func (c *core) mailboxAddresses() map[int64]string {
	out := map[int64]string{}
	mailboxes, err := models.ListMailboxes(c.db)
	if err != nil {
		slog.Warn(fmt.Sprintf("failed to list mailboxes: %v", err))
		return out
	}
	for _, mb := range mailboxes {
		out[mb.ID] = mb.Address
	}
	return out
}

func formatDuration(d time.Duration) string {
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	sec := int(d.Seconds()) % 60
	return fmt.Sprintf("%dh %dm %ds", h, m, sec)
}
