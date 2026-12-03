package modules

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/template"
	"time"

	"mailcare/app/models"
	"mailcare/app/modules/agent"
	"mailcare/app/modules/mailengine"
	"mailcare/app/modules/wording"
)

// Notification mails (the system design document (Documents) 7.4).
//
// The settings live in the settings table (SMTP connection, recipients,
// time, interval, public URL). A notification collects, from the index of
// every mailbox, the actionable open groups that have a completed agent
// report and sends one text/plain mail to each selected user that has a
// notification address, rendered in that user's language and time zone
// (MailLocale; templates/mail/notification_<language>.txt). The scheduler
// queues a notify job when the notify time arrives and the interval since
// the last mail has elapsed.

const (
	// The mail templates inside EmbeddedFS are
	// templates/mail/<kind>_<language>.txt (mailTemplatePath). All
	// user-facing text of the mails lives there, never in Go source; the
	// category names come from the Web UI's language files
	// (loadCategoryLabels), so they are written once for both.
	notifyTemplateKind  = "notification"
	testTemplateKind    = "test"
	notifyTestPrefix    = "test:" // notify job target for a test mail
	notifyMaxRecipients = 100
)

// MailLocale is the language and the time zone a mail is rendered in.
type MailLocale struct {
	Language string         // a user language (ja | en); templates missing for it fall back to Japanese
	Location *time.Location // dates and times of the mail
}

// DefaultMailLocale is used for mails that go to no known user: Japanese
// and the server's local time.
func DefaultMailLocale() MailLocale {
	return MailLocale{Language: models.DefaultLanguage, Location: time.Local}
}

// MailLocaleFor returns the locale of a user: the user's language and time
// zone (the defaults when unset or not loadable).
func MailLocaleFor(u *models.User) MailLocale {
	loc := DefaultMailLocale()
	if u == nil {
		return loc
	}
	if lang := strings.TrimSpace(u.Language); lang != "" {
		loc.Language = lang
	}
	if tz := strings.TrimSpace(u.Timezone); tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc.Location = l
		}
	}
	return loc
}

// MailLocaleForAddress returns the locale of the user whose notification
// address is address, or fallback when no user has it.
func MailLocaleForAddress(db *sql.DB, address string, fallback MailLocale) MailLocale {
	if norm, err := NormalizeEmail(address); err == nil && norm != "" {
		if u, err := models.GetUserByEmail(db, norm); err == nil {
			return MailLocaleFor(u)
		}
	}
	return fallback
}

// key identifies a locale for caching rendered mails.
func (l MailLocale) key() string {
	return l.Language + "|" + l.Location.String()
}

// mailTemplatePath returns the template file of a kind for a language, or
// the Japanese one when EmbeddedFS has none for the language.
func mailTemplatePath(kind, language string) string {
	path := "templates/mail/" + kind + "_" + language + ".txt"
	if EmbeddedFS != nil && language != models.DefaultLanguage {
		if _, err := fs.Stat(EmbeddedFS, path); err == nil {
			return path
		}
	}
	return "templates/mail/" + kind + "_" + models.DefaultLanguage + ".txt"
}

// NotificationSettings is the resolved notification configuration.
type NotificationSettings struct {
	SMTP            SMTPConfig // Password is filled only when resolved with the master key
	SMTPPasswordSet bool
	PublicBaseURL   string
	Enabled         bool
	Times           []string // HH:MM local, sorted, at least one
	IntervalDays    int
	UserIDs         []int64
	LastSentAt      sql.NullTime
}

// ResolveNotificationSettings reads the notification settings (saved >
// default). key decrypts the SMTP password; nil leaves it empty.
func ResolveNotificationSettings(db *sql.DB, key []byte) (*NotificationSettings, error) {
	s := &NotificationSettings{
		SMTP: SMTPConfig{
			Host:     models.GetSetting(db, SettingSMTPHost),
			Port:     resolveInt(db, SettingSMTPPort, 0, DefaultSMTPPort),
			Security: resolveStr(db, SettingSMTPSecurity, "", DefaultSMTPSecurity),
			Username: models.GetSetting(db, SettingSMTPUsername),
			From:     models.GetSetting(db, SettingSMTPFrom),
		},
		PublicBaseURL: models.GetSetting(db, SettingPublicBaseURL),
		Enabled:       models.GetSetting(db, SettingNotifyEnabled) == "1",
		Times:         ResolveNotifyTimes(db),
		IntervalDays:  resolveInt(db, SettingNotifyInterval, 0, DefaultNotifyIntervalDays),
		UserIDs:       ParseNotifyUserIDs(models.GetSetting(db, SettingNotifyUserIDs)),
	}
	if ValidateSMTPSecurity(s.SMTP.Security) != nil {
		s.SMTP.Security = DefaultSMTPSecurity
	}
	if ValidateNotifyInterval(s.IntervalDays) != nil {
		s.IntervalDays = DefaultNotifyIntervalDays
	}
	if enc := models.GetSetting(db, SettingSMTPPasswordEnc); enc != "" {
		s.SMTPPasswordSet = true
		if key != nil {
			password, err := DecryptSecret(key, enc)
			if err != nil {
				return nil, fmt.Errorf("SMTP password: %w", err)
			}
			s.SMTP.Password = password
		}
	}
	if raw := models.GetSetting(db, SettingNotifyLastSent); raw != "" {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			s.LastSentAt = sql.NullTime{Time: t, Valid: true}
		}
	}
	return s, nil
}

// ParseNotifyUserIDs parses the comma-separated user id list (invalid
// entries are dropped, duplicates removed, ascending).
func ParseNotifyUserIDs(s string) []int64 {
	seen := map[int64]bool{}
	out := []int64{} // never nil so that JSON output shows [] rather than null
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil || id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// FormatNotifyUserIDs joins user ids for storage.
func FormatNotifyUserIDs(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

// DefaultNotifyTimeList returns DefaultNotifyTimes as a slice.
func DefaultNotifyTimeList() []string {
	times, _ := ParseCheckTimes([]string{DefaultNotifyTimes})
	return times
}

// ParseNotifyTimes parses notification times the way the sync times are
// parsed (ParseCheckTimes: "HH:MM" or "H:MM" entries, each entry may be a
// comma-separated list; normalized, sorted, duplicates dropped). An empty
// input gives the default schedule (DefaultNotifyTimes): the times decide
// when the notification is sent, and notify_enabled switches it off.
func ParseNotifyTimes(inputs []string) ([]string, error) {
	times, err := ParseCheckTimes(inputs)
	if err != nil {
		return nil, wording.New("validation.common.timeFormat",
			fmt.Sprintf("invalid notify_time %q (use HH:MM times, 00:00-23:59, separated by commas)", strings.TrimSpace(strings.Join(inputs, ","))))
	}
	if len(times) == 0 {
		return DefaultNotifyTimeList(), nil
	}
	return times, nil
}

// ResolveNotifyTimes returns the notification times (saved > default). A
// saved value that fails to parse falls back to the default with a log
// line.
func ResolveNotifyTimes(db *sql.DB) []string {
	saved := models.GetSetting(db, SettingNotifyTime)
	times, err := ParseNotifyTimes([]string{saved})
	if err != nil {
		slog.Warn(fmt.Sprintf("ignoring invalid saved notify_time %q: %v", saved, err))
		return DefaultNotifyTimeList()
	}
	return times
}

// ValidateNotifyInterval checks the interval in days.
func ValidateNotifyInterval(n int) error {
	if n < MinNotifyIntervalDays || n > MaxNotifyIntervalDays {
		return wording.New("validation.common.numberOutOfRange",
			fmt.Sprintf("notify_interval_days must be between %d and %d", MinNotifyIntervalDays, MaxNotifyIntervalDays)).
			With("min", MinNotifyIntervalDays).With("max", MaxNotifyIntervalDays)
	}
	return nil
}

// ValidateNotifyUserIDs checks that every id names an existing user and
// returns the deduplicated, sorted list.
func ValidateNotifyUserIDs(db *sql.DB, ids []int64) ([]int64, error) {
	if len(ids) > notifyMaxRecipients {
		return nil, wording.New("validation.notification.recipientsTooMany", fmt.Sprintf("at most %d recipients can be selected", notifyMaxRecipients)).
			With("max", notifyMaxRecipients)
	}
	seen := map[int64]bool{}
	var out []int64
	for _, id := range ids {
		if id <= 0 {
			return nil, wording.New("validation.notification.recipientNotFound", fmt.Sprintf("invalid user id %d", id))
		}
		if seen[id] {
			continue
		}
		if _, err := models.GetUserByID(db, id); err == sql.ErrNoRows {
			return nil, wording.New("validation.notification.recipientNotFound", fmt.Sprintf("user %d not found", id))
		} else if err != nil {
			return nil, err
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// NormalizePublicBaseURL trims the URL and its trailing slash and checks
// that it is empty or an absolute http(s) URL.
func NormalizePublicBaseURL(s string) (string, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", wording.New("validation.common.urlFormat", "public_base_url must be an absolute http or https URL")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", wording.New("validation.notification.publicUrlQuery", "public_base_url must not carry a query or fragment")
	}
	return s, nil
}

// NotificationInput carries the fields of a settings update; nil fields are
// left unchanged. An empty SMTPPassword also leaves the password unchanged;
// ClearSMTPPassword removes the stored one.
type NotificationInput struct {
	SMTPHost          *string
	SMTPPort          *int
	SMTPSecurity      *string
	SMTPUsername      *string
	SMTPPassword      *string
	ClearSMTPPassword bool
	SMTPFrom          *string
	PublicBaseURL     *string
	Enabled           *bool
	Times             *[]string // HH:MM entries (each may be a comma-separated list); empty = DefaultNotifyTimes
	IntervalDays      *int
	UserIDs           *[]int64
}

// SaveNotificationSettings validates every given field and persists them
// together, in one transaction (values equal to the code default delete the
// row). key is needed only when a password is given. The password belongs
// to the username: without a username (no authentication) the stored
// password is removed and none is needed; setting a username, or removing
// the password while a username stays, needs a password typed or stored
// (errSMTPPasswordMissing otherwise). While a password is stored, an update
// that changes the host, port, security mode or username to another
// non-empty one must carry the password too (ErrSMTPPasswordRequired
// otherwise; nothing is saved): the stored password serves the server it
// was saved for and is never pointed at another one. The saved values are
// read for those checks and the fields written under the settings lock
// (settingsMu), so that a concurrent change cannot point the stored
// password at another server either.
func SaveNotificationSettings(db *sql.DB, key []byte, in *NotificationInput) error {
	return withSettingsLock(func() error { return saveNotificationSettings(db, key, in) })
}

// saveNotificationSettings is SaveNotificationSettings without the lock.
func saveNotificationSettings(db *sql.DB, key []byte, in *NotificationInput) error {
	type write = settingWrite
	var writes []write
	saved, err := ResolveNotificationSettings(db, nil)
	if err != nil {
		return err
	}
	// The values after this update, for the check that notifications are on
	// only with an SMTP host and a sender address.
	enabled, host, from := saved.Enabled, saved.SMTP.Host, saved.SMTP.From
	if in.SMTPHost != nil {
		host = strings.TrimSpace(*in.SMTPHost)
		if strings.ContainsAny(host, " /\\@") {
			return wording.New("validation.connection.hostInvalid", "smtp_host must be a host name or IP address")
		}
		writes = append(writes, write{SettingSMTPHost, host, host == ""})
	}
	if in.SMTPPort != nil {
		if *in.SMTPPort < 1 || *in.SMTPPort > 65535 {
			return errSMTPPortInvalid
		}
		writes = append(writes, write{SettingSMTPPort, strconv.Itoa(*in.SMTPPort), *in.SMTPPort == DefaultSMTPPort})
	}
	if in.SMTPSecurity != nil {
		sec := strings.ToLower(strings.TrimSpace(*in.SMTPSecurity))
		if sec == "" {
			sec = DefaultSMTPSecurity
		}
		if err := ValidateSMTPSecurity(sec); err != nil {
			return err
		}
		writes = append(writes, write{SettingSMTPSecurity, sec, sec == DefaultSMTPSecurity})
	}
	username := saved.SMTP.Username
	if in.SMTPUsername != nil {
		username = strings.TrimSpace(*in.SMTPUsername)
		writes = append(writes, write{SettingSMTPUsername, username, username == ""})
	}
	passwordGiven := in.SMTPPassword != nil && *in.SMTPPassword != ""
	passwordMissing := false
	switch {
	case username == "":
		// No authentication: the stored password goes (a typed one is not
		// kept either).
		if saved.SMTPPasswordSet {
			writes = append(writes, write{SettingSMTPPasswordEnc, "", true})
		}
	case passwordGiven:
		if key == nil {
			return errors.New("the master key is required to store the SMTP password")
		}
		enc, err := EncryptSecret(key, *in.SMTPPassword)
		if err != nil {
			return err
		}
		writes = append(writes, write{SettingSMTPPasswordEnc, enc, false})
	case in.ClearSMTPPassword:
		passwordMissing = true
	case !saved.SMTPPasswordSet:
		// A username set now needs a password (a saved one without a
		// password is left alone while it is not changed).
		passwordMissing = in.SMTPUsername != nil
	}
	if in.SMTPFrom != nil {
		from, err = NormalizeEmail(*in.SMTPFrom)
		if err != nil {
			return fmt.Errorf("smtp_from: %w", err)
		}
		writes = append(writes, write{SettingSMTPFrom, from, from == ""})
	}
	if in.PublicBaseURL != nil {
		base, err := NormalizePublicBaseURL(*in.PublicBaseURL)
		if err != nil {
			return err
		}
		writes = append(writes, write{SettingPublicBaseURL, base, base == ""})
	}
	if in.Enabled != nil {
		enabled = *in.Enabled
		writes = append(writes, write{SettingNotifyEnabled, "1", !*in.Enabled})
	}
	if enabled && (host == "" || from == "") {
		return errNotifySMTPRequired
	}
	if in.Times != nil {
		times, err := ParseNotifyTimes(*in.Times)
		if err != nil {
			return err
		}
		value := FormatCheckTimes(times)
		writes = append(writes, write{SettingNotifyTime, value, value == DefaultNotifyTimes})
	}
	if in.IntervalDays != nil {
		if err := ValidateNotifyInterval(*in.IntervalDays); err != nil {
			return err
		}
		writes = append(writes, write{SettingNotifyInterval, strconv.Itoa(*in.IntervalDays), *in.IntervalDays == DefaultNotifyIntervalDays})
	}
	if in.UserIDs != nil {
		ids, err := ValidateNotifyUserIDs(db, *in.UserIDs)
		if err != nil {
			return err
		}
		value := FormatNotifyUserIDs(ids)
		writes = append(writes, write{SettingNotifyUserIDs, value, value == ""})
	}
	if passwordMissing {
		return errSMTPPasswordMissing
	}
	if username != "" && !passwordGiven && saved.SMTPPasswordSet && smtpConnectionChanged(saved, in) {
		return ErrSMTPPasswordRequired
	}
	// One transaction: a failure never leaves half of the SMTP settings.
	return persistSettings(db, writes)
}

// smtpConnectionChanged reports whether in changes the SMTP host, port,
// security mode or username away from the saved values (compared after the
// same normalization the update applies). Callers ask only while a username
// stays: clearing it removes the stored password instead.
func smtpConnectionChanged(saved *NotificationSettings, in *NotificationInput) bool {
	if in.SMTPHost != nil && strings.TrimSpace(*in.SMTPHost) != saved.SMTP.Host {
		return true
	}
	if in.SMTPPort != nil && *in.SMTPPort != saved.SMTP.Port {
		return true
	}
	if in.SMTPSecurity != nil {
		sec := strings.ToLower(strings.TrimSpace(*in.SMTPSecurity))
		if sec == "" {
			sec = DefaultSMTPSecurity
		}
		if sec != saved.SMTP.Security {
			return true
		}
	}
	if in.SMTPUsername != nil && strings.TrimSpace(*in.SMTPUsername) != saved.SMTP.Username {
		return true
	}
	return false
}

// SetNotifyLastSent records the time of the last notification mail.
func SetNotifyLastSent(db *sql.DB, t time.Time) error {
	return withSettingsLock(func() error { return models.SetSetting(db, SettingNotifyLastSent, t.UTC().Format(time.RFC3339)) })
}

// EffectiveBaseURL is the public URL used for links: public_base_url when
// set, otherwise http://<saved web_listen or localhost>:<saved web_port>.
// The running server uses BaseURLFor with its actual listen address.
func EffectiveBaseURL(db *sql.DB, s *NotificationSettings) string {
	return BaseURLFor(s, ResolveWebListen(db, ""), ResolveWebPort(db, 0))
}

// BaseURLFor is EffectiveBaseURL for a known listen address and port.
func BaseURLFor(s *NotificationSettings, webListen string, webPort int) string {
	if s != nil && s.PublicBaseURL != "" {
		return s.PublicBaseURL
	}
	host := webListen
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "localhost"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	if webPort <= 0 {
		webPort = DefaultWebPort
	}
	return fmt.Sprintf("http://%s:%d", host, webPort)
}

// NotificationRecipients returns the selected users and the addresses of
// those among them that have one (sorted by username, deduplicated).
func NotificationRecipients(db *sql.DB, s *NotificationSettings) (selected []*models.User, addresses []string, err error) {
	selected, err = models.ListUsersByIDs(db, s.UserIDs)
	if err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	for _, u := range selected {
		if u.Email == "" || seen[u.Email] {
			continue
		}
		seen[u.Email] = true
		addresses = append(addresses, u.Email)
	}
	return selected, addresses, nil
}

// --- Timing ---

// localDateOf returns the local calendar day of t at 00:00.
func localDateOf(t time.Time) time.Time {
	t = t.In(time.Local)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// daysBetween counts the calendar days from a to b (both local dates).
func daysBetween(a, b time.Time) int {
	return int(localDateOf(b).Sub(localDateOf(a)).Round(24*time.Hour).Hours() / 24)
}

// notifyDay reports whether the local day of t is a notification day: no
// notification mail was sent yet, or the last one was sent on that same day
// (every listed time of the day sends), or IntervalDays calendar days or
// more after it.
func notifyDay(s *NotificationSettings, t time.Time) bool {
	if !s.LastSentAt.Valid {
		return true
	}
	d := daysBetween(s.LastSentAt.Time, t)
	return d == 0 || d >= s.IntervalDays
}

// NotifyDue returns the notification times the scheduler fires at now:
// notifications are enabled, the occurrence of the time lies in (last, now]
// and was not fired yet (fired maps each HH:MM to the "YYYY-MM-DD HH:MM" of
// its last firing, so the same minute never fires twice, as with the sync
// times), and it falls on a notification day (notifyDay). An occurrence
// before the scheduler started is never fired afterwards. The caller
// records every returned time in fired and queues one notification.
func NotifyDue(last, now time.Time, s *NotificationSettings, fired map[string]string) []dueTime {
	if s == nil || !s.Enabled {
		return nil
	}
	var due []dueTime
	for _, d := range dueCheckTimes(last, now, s.Times, fired) {
		if notifyDay(s, d.at) {
			due = append(due, d)
		}
	}
	return due
}

// NextNotifyAt returns the next time a notification will be sent: the first
// occurrence of a listed time after now that falls on a notification day
// (false when notifications are disabled or no time is set).
func NextNotifyAt(now time.Time, s *NotificationSettings) (time.Time, bool) {
	if s == nil || !s.Enabled {
		return time.Time{}, false
	}
	now = now.In(time.Local)
	// A notification day comes at the latest IntervalDays days after the
	// last mail; a last mail dated in the future (the clock was set back)
	// moves it further.
	days := s.IntervalDays + 1
	if s.LastSentAt.Valid {
		if ahead := daysBetween(now, s.LastSentAt.Time); ahead > 0 {
			days += ahead
		}
	}
	for offset := 0; offset <= days; offset++ {
		day := now.AddDate(0, 0, offset)
		for _, hm := range s.Times {
			h, m, ok := parseClock(hm)
			if !ok {
				continue
			}
			cand := time.Date(day.Year(), day.Month(), day.Day(), h, m, 0, 0, time.Local)
			if cand.After(now) && notifyDay(s, cand) {
				return cand, true
			}
		}
	}
	return time.Time{}, false
}

// --- Content ---

// NotificationGroup is one block of the mail.
type NotificationGroup struct {
	GroupKey       string
	Category       string
	CategoryLabel  string
	UnitValue      string
	Authority      string
	MessageCount   int
	RecipientCount int
	FirstSeen      string // "2006-01-02 15:04" in the recipient's time zone ("" when unknown)
	LastSeen       string
	Summary        string
	// NeedsReview is true when the agent could not establish the cause
	// from the notices (report confidence "low").
	NeedsReview bool
	URL         string
	// ReasonLabel and Note are what the user chose and wrote when marking
	// a group resolved or ignored (the groups sent back for a re-check;
	// ReasonLabel in the recipient's language, "" when none was chosen;
	// Note folded onto one line).
	ReasonLabel string
	Note        string

	state, reason       string       // groups.state / groups.state_reason before rendering
	firstSeen, lastSeen sql.NullTime // FirstSeen / LastSeen before rendering
}

// NotificationMailbox is the heading of one mail address: its open
// actionable groups with a completed report (Groups) and its resolved and
// ignored groups sent back for a re-check.
type NotificationMailbox struct {
	ID              int64
	Address         string
	DisplayName     string
	Groups          []NotificationGroup
	ResolvedRecheck []NotificationGroup
	IgnoredRecheck  []NotificationGroup
}

// count is the number of groups of the mailbox in the mail.
func (mb *NotificationMailbox) count() int {
	return len(mb.Groups) + len(mb.ResolvedRecheck) + len(mb.IgnoredRecheck)
}

// Notification is the rendered mail and the data it was built from.
type Notification struct {
	Date      string // YYYY-MM-DD in the recipient's time zone
	Total     int
	BaseURL   string
	Mailboxes []NotificationMailbox
	Subject   string
	Body      string
}

// BuildNotification collects the groups (collectNotification) and renders
// the mail for one locale (renderNotificationFor). Total is 0 when there is
// nothing to send.
func BuildNotification(ctx context.Context, db *sql.DB, mailsRoot, baseURL string, now time.Time, loc MailLocale) (*Notification, error) {
	mailboxes, err := collectNotification(ctx, db, mailsRoot, baseURL)
	if err != nil {
		return nil, err
	}
	return renderNotificationFor(mailboxes, baseURL, now, loc)
}

// collectNotification collects, from the index of every mailbox, the
// actionable open groups that have a completed agent report and the
// resolved and ignored groups sent back for a re-check (language
// independent; the labels and the dates are filled per recipient by
// renderNotificationFor). Mailboxes without an index are skipped; a
// mailbox whose index cannot be opened is logged and skipped.
func collectNotification(ctx context.Context, db *sql.DB, mailsRoot, baseURL string) ([]NotificationMailbox, error) {
	baseURL = strings.TrimRight(baseURL, "/")
	mailboxes, err := models.ListMailboxes(db)
	if err != nil {
		return nil, err
	}
	sort.Slice(mailboxes, func(i, j int) bool { return mailboxes[i].Address < mailboxes[j].Address })
	var out []NotificationMailbox
	for _, mb := range mailboxes {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, err := os.Stat(mailengine.MailboxIndexPath(mailsRoot, mb.Address)); err != nil {
			continue
		}
		entry, err := collectNotificationGroups(ctx, mailsRoot, mb, baseURL)
		if err != nil {
			slog.Warn(fmt.Sprintf("notification: %s skipped: %v", mb.Address, err))
			continue
		}
		if entry.count() == 0 {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// renderNotificationFor renders the mail of the collected groups in one
// locale: the category labels of its language, the dates in its time zone
// and the template of its language. The report summaries stay as the agent
// wrote them.
func renderNotificationFor(mailboxes []NotificationMailbox, baseURL string, now time.Time, loc MailLocale) (*Notification, error) {
	lang, err := LoadLanguageFile(loc.Language)
	if err != nil {
		return nil, fmt.Errorf("category labels: %w", err)
	}
	labels := lang.categoryLabels()
	localize := func(in []NotificationGroup) []NotificationGroup {
		out := make([]NotificationGroup, 0, len(in))
		for _, g := range in {
			g.CategoryLabel = labels[g.Category]
			if g.CategoryLabel == "" {
				g.CategoryLabel = g.Category
			}
			g.FirstSeen, g.LastSeen = localStamp(g.firstSeen, loc.Location), localStamp(g.lastSeen, loc.Location)
			if g.reason != "" {
				g.ReasonLabel = lang.T(StateReasonKey(g.state, g.reason), nil)
			}
			out = append(out, g)
		}
		return out
	}
	n := &Notification{Date: now.In(loc.Location).Format("2006-01-02"), BaseURL: strings.TrimRight(baseURL, "/")}
	for _, mb := range mailboxes {
		mb.Groups, mb.ResolvedRecheck, mb.IgnoredRecheck =
			localize(mb.Groups), localize(mb.ResolvedRecheck), localize(mb.IgnoredRecheck)
		n.Mailboxes = append(n.Mailboxes, mb)
		n.Total += mb.count()
	}
	subject, body, err := renderSubjectAndBody(mailTemplatePath(notifyTemplateKind, loc.Language), n)
	if err != nil {
		return nil, err
	}
	n.Subject, n.Body = subject, body
	return n, nil
}

// collectNotificationGroups reads, from the index of one mailbox, the open
// actionable groups with a completed report and the resolved and ignored
// groups sent back for a re-check (with or without a report: a
// recipient-side group is never analyzed).
func collectNotificationGroups(ctx context.Context, mailsRoot string, mb *models.Mailbox, baseURL string) (NotificationMailbox, error) {
	entry := NotificationMailbox{ID: mb.ID, Address: mb.Address, DisplayName: mb.DisplayName}
	idx, err := mailengine.OpenIndex(ctx, mailsRoot, mb.Address, nil)
	if err != nil {
		return entry, err
	}
	defer idx.Close()
	actionable, recheck := true, true
	open, err := models.ListGroups(idx, models.GroupFilter{State: GroupStateOpen, Actionable: &actionable})
	if err != nil {
		return entry, err
	}
	sentBack, err := models.ListGroups(idx, models.GroupFilter{Recheck: &recheck})
	if err != nil {
		return entry, err
	}
	reports, err := models.LatestCompletedAgentReports(idx)
	if err != nil {
		return entry, err
	}
	build := func(g *models.BounceGroup, report *models.AgentReport) NotificationGroup {
		n := NotificationGroup{
			GroupKey: g.GroupKey, Category: g.Category, UnitValue: g.UnitValue, Authority: g.Authority,
			MessageCount: g.MessageCount, RecipientCount: g.RecipientCount, URL: GroupURL(baseURL, mb.ID, g.GroupKey),
			Note: strings.Join(strings.Fields(g.StateNote.String), " "), state: g.State, reason: g.StateReason.String,
			firstSeen: g.FirstSeen, lastSeen: g.LastSeen,
		}
		if report != nil {
			n.Summary = strings.TrimSpace(report.Summary)
			if n.Summary == "" {
				n.Summary = firstParagraph(report.ReportMarkdown)
			}
			n.NeedsReview = report.Confidence == agent.ConfidenceLow
		}
		return n
	}
	for _, g := range open {
		if report := reports[g.GroupKey]; report != nil {
			entry.Groups = append(entry.Groups, build(g, report))
		}
	}
	for _, g := range sentBack {
		switch g.State {
		case GroupStateResolved:
			entry.ResolvedRecheck = append(entry.ResolvedRecheck, build(g, reports[g.GroupKey]))
		case GroupStateIgnored:
			entry.IgnoredRecheck = append(entry.IgnoredRecheck, build(g, reports[g.GroupKey]))
		}
	}
	return entry, nil
}

// StateReasonKey is the language-file key of the reason code chosen with a
// state (value.resolveAction.<code> for resolved, value.ignoreReason.<code>
// for ignored).
func StateReasonKey(state, reason string) string {
	if state == GroupStateResolved {
		return "value.resolveAction." + reason
	}
	return "value.ignoreReason." + reason
}

// GroupURL is the link to a group in the Web UI.
func GroupURL(baseURL string, mailboxID int64, groupKey string) string {
	return fmt.Sprintf("%s/alerts/%d/groups/%s", strings.TrimRight(baseURL, "/"), mailboxID, url.PathEscape(groupKey))
}

// localStamp renders a date and time in a time zone ("" when NULL).
func localStamp(t sql.NullTime, loc *time.Location) string {
	if !t.Valid {
		return ""
	}
	return t.Time.In(loc).Format("2006-01-02 15:04")
}

// firstParagraph returns the first paragraph of a Markdown report that is
// not a heading, joined into one line.
func firstParagraph(markdown string) string {
	var lines []string
	for _, raw := range strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			if len(lines) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "#") {
			if len(lines) > 0 {
				break
			}
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, " ")
}

// mailTemplate parses one template file of EmbeddedFS.
func mailTemplate(name string) (*template.Template, error) {
	if EmbeddedFS == nil {
		return nil, errors.New("mail templates are not available")
	}
	tpl, err := template.ParseFS(EmbeddedFS, name)
	if err != nil {
		return nil, fmt.Errorf("mail template %s: %w", name, err)
	}
	return tpl, nil
}

// renderSubjectAndBody executes the "subject" and "body" templates of a file.
func renderSubjectAndBody(name string, data any) (subject, body string, err error) {
	tpl, err := mailTemplate(name)
	if err != nil {
		return "", "", err
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, "subject", data); err != nil {
		return "", "", fmt.Errorf("mail template %s (subject): %w", name, err)
	}
	subject = strings.Join(strings.Fields(buf.String()), " ")
	buf.Reset()
	if err := tpl.ExecuteTemplate(&buf, "body", data); err != nil {
		return "", "", fmt.Errorf("mail template %s (body): %w", name, err)
	}
	body = strings.TrimLeft(buf.String(), "\n") + "\n"
	return subject, body, nil
}

// loadCategoryLabels reads the category names of a language
// (value.category.<category>.label) from the Web UI's language file
// (LoadLanguageFile: the Japanese one when there is no file for the
// language).
func loadCategoryLabels(language string) (map[string]string, error) {
	f, err := LoadLanguageFile(language)
	if err != nil {
		return nil, fmt.Errorf("category labels: %w", err)
	}
	return f.categoryLabels(), nil
}

// --- Sending ---

// ErrSMTPPasswordRequired is returned by SaveNotificationSettings and
// SMTPConfigForTest when a password is stored, the request changes the
// connection settings (host, port, security, username) and gives no
// password.
var ErrSMTPPasswordRequired = wording.New("validation.connection.passwordRequiredOnChange", "smtp_password is required when the connection settings change")

var errSMTPPortInvalid = wording.New("validation.common.numberOutOfRange", "smtp_port must be between 1 and 65535").With("min", 1).With("max", 65535)

// errSMTPPasswordMissing refuses a username without a password, typed or
// stored (the SMTP server would refuse the login).
var errSMTPPasswordMissing = wording.New("validation.connection.passwordRequired", "smtp_password is required with smtp_username")

// errNotifySMTPRequired refuses notifications switched on (or left on) without
// an SMTP host or a sender address: nothing could be sent.
var errNotifySMTPRequired = wording.New("validation.notification.smtpRequired", "notifications need the SMTP host and the sender address")

// SMTPTestInput carries the connection values a test mail may try instead of
// the saved ones; nil fields (and an empty password) mean the saved values.
type SMTPTestInput struct {
	Host     *string
	Port     *int
	Security *string
	Username *string
	Password *string
	From     *string
}

// SMTPConfigForTest builds the SMTP configuration of a test mail from the
// saved settings and the values given in the request. Without a username no
// password is used; with one a password is needed (errSMTPPasswordMissing
// otherwise). The stored password is used only when the host, port,
// security mode and username are the saved ones; as soon as one of them
// differs the request must carry a password (ErrSMTPPasswordRequired
// otherwise), so that the stored password can never be sent to a server
// other than the one it was saved for.
func SMTPConfigForTest(db *sql.DB, key []byte, in *SMTPTestInput) (SMTPConfig, error) {
	saved, err := ResolveNotificationSettings(db, key)
	if err != nil {
		return SMTPConfig{}, err
	}
	cfg := saved.SMTP
	cfg.Password = ""
	if in == nil {
		in = &SMTPTestInput{}
	}
	if in.Host != nil {
		cfg.Host = strings.TrimSpace(*in.Host)
	}
	if in.Port != nil {
		if *in.Port < 1 || *in.Port > 65535 {
			return SMTPConfig{}, errSMTPPortInvalid
		}
		cfg.Port = *in.Port
	}
	if in.Security != nil {
		sec := strings.ToLower(strings.TrimSpace(*in.Security))
		if sec == "" {
			sec = DefaultSMTPSecurity
		}
		if err := ValidateSMTPSecurity(sec); err != nil {
			return SMTPConfig{}, err
		}
		cfg.Security = sec
	}
	if in.Username != nil {
		cfg.Username = strings.TrimSpace(*in.Username)
	}
	if in.From != nil {
		from, err := NormalizeEmail(*in.From)
		if err != nil {
			return SMTPConfig{}, fmt.Errorf("smtp_from: %w", err)
		}
		cfg.From = from
	}
	if cfg.Username == "" {
		return cfg, nil
	}
	if in.Password != nil && *in.Password != "" {
		cfg.Password = *in.Password
		return cfg, nil
	}
	if !saved.SMTPPasswordSet {
		return SMTPConfig{}, errSMTPPasswordMissing
	}
	sameServer := cfg.Host == saved.SMTP.Host && cfg.Port == saved.SMTP.Port &&
		cfg.Security == saved.SMTP.Security && cfg.Username == saved.SMTP.Username
	if !sameServer {
		return SMTPConfig{}, ErrSMTPPasswordRequired
	}
	cfg.Password = saved.SMTP.Password
	return cfg, nil
}

// TestSMTP sends a short mail that only proves the SMTP settings work,
// rendered in the given locale.
func TestSMTP(ctx context.Context, cfg SMTPConfig, to string, loc MailLocale) error {
	to, err := NormalizeEmail(to)
	if err != nil {
		return err
	}
	if to == "" {
		return wording.New("validation.notification.testRecipientRequired", "recipient address is required")
	}
	if !cfg.Configured() {
		return ErrSMTPNotConfigured
	}
	port := cfg.Port
	if port <= 0 {
		port = DefaultSMTPPort
	}
	subject, body, err := renderSubjectAndBody(mailTemplatePath(testTemplateKind, loc.Language), map[string]any{
		"Date": time.Now().In(loc.Location).Format("2006-01-02 15:04"), "Host": cfg.Host, "Port": port,
		"Security": cfg.Security, "From": cfg.From,
	})
	if err != nil {
		return err
	}
	if err := SendMail(ctx, cfg, cfg.From, []string{to}, subject, body); err != nil {
		// The words of the server are the useful part; the Web UI shows them
		// as the detail of its message.
		return wording.New("result.notification.testFailed", err.Error()).With("detail", err.Error())
	}
	return nil
}

// NotificationResult reports what SendNotification did.
type NotificationResult struct {
	Sent       bool
	Skipped    string   // why nothing was sent ("" when Sent)
	Recipients []string // the addresses the mail was delivered to
	Failures   []string // "<address>: <error>" for the addresses it could not be delivered to
	Groups     int
}

// Skipped reasons (stored in the job result as "skipped: <reason>").
const (
	SkipSMTPNotConfigured  = "SMTP host or sender address is not set"
	SkipNoRecipient        = "no recipient is selected"
	SkipRecipientsNoEmail  = "none of the selected recipients has an email address"
	SkipNoActionableGroups = "no open actionable group has a completed report and no group was sent back for a re-check"
)

// SendNotification applies the send conditions of the design (SMTP
// configured, at least one recipient with an address, at least one group)
// and sends one mail to each recipient in that user's language and time
// zone (the groups are collected once; the mail is rendered once per
// locale). The time is recorded when at least one mail was delivered; the
// addresses that failed are listed in Failures, and only when every mail
// failed is an error returned. notify_enabled is not checked here: it only
// gates the scheduled sending (NotifyDue), so "send now" works while the
// schedule is off. A failed condition is not an error: the result says why
// nothing was sent.
func SendNotification(ctx context.Context, db *sql.DB, key []byte, mailsRoot string, now time.Time) (*NotificationResult, error) {
	s, err := ResolveNotificationSettings(db, key)
	if err != nil {
		return nil, err
	}
	res := &NotificationResult{}
	if !s.SMTP.Configured() {
		res.Skipped = SkipSMTPNotConfigured
		return res, nil
	}
	selected, _, err := NotificationRecipients(db, s)
	if err != nil {
		return nil, err
	}
	recipients := notificationTargets(selected)
	switch {
	case len(selected) == 0:
		res.Skipped = SkipNoRecipient
		return res, nil
	case len(recipients) == 0:
		res.Skipped = SkipRecipientsNoEmail
		return res, nil
	}
	baseURL := EffectiveBaseURL(db, s)
	mailboxes, err := collectNotification(ctx, db, mailsRoot, baseURL)
	if err != nil {
		return nil, err
	}
	for _, mb := range mailboxes {
		res.Groups += mb.count()
	}
	if res.Groups == 0 {
		res.Skipped = SkipNoActionableGroups
		return res, nil
	}
	rendered := map[string]*Notification{}
	var errs []error
	for _, u := range recipients {
		loc := MailLocaleFor(u)
		n := rendered[loc.key()]
		if n == nil {
			if n, err = renderNotificationFor(mailboxes, baseURL, now, loc); err != nil {
				return nil, err
			}
			rendered[loc.key()] = n
		}
		if err := SendMail(ctx, s.SMTP, s.SMTP.From, []string{u.Email}, n.Subject, n.Body); err != nil {
			res.Failures = append(res.Failures, u.Email+": "+err.Error())
			errs = append(errs, fmt.Errorf("%s: %w", u.Email, err))
			continue
		}
		res.Recipients = append(res.Recipients, u.Email)
	}
	if len(res.Recipients) == 0 {
		return res, errors.Join(errs...)
	}
	res.Sent = true
	if err := SetNotifyLastSent(db, now); err != nil {
		slog.Error(fmt.Sprintf("failed to record the notification time: %v", err))
	}
	return res, nil
}

// notificationTargets returns the selected users that have a notification
// address, one per address (the first user wins).
func notificationTargets(selected []*models.User) []*models.User {
	seen := map[string]bool{}
	var out []*models.User
	for _, u := range selected {
		if u.Email == "" || seen[u.Email] {
			continue
		}
		seen[u.Email] = true
		out = append(out, u)
	}
	return out
}
