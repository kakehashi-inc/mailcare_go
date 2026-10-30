package workers

import (
	"database/sql"
	"time"

	"mailcare/app/models"
	"mailcare/app/modules"
	"mailcare/app/modules/agent"
	"mailcare/app/modules/mailengine"
)

// Response DTOs (see the system design document (Documents) section 9.3). Times are
// RFC 3339 in UTC; nullable times are null.

func timeString(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func nullTimeString(t sql.NullTime) *string {
	if !t.Valid {
		return nil
	}
	s := timeString(t.Time)
	return &s
}

// stringOrNil returns nil for "" (a value the source did not tell).
func stringOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// nullString converts a nullable string (nil when NULL).
func nullString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// StateChangeDTO is one entry of the state history of a group. Reason is
// the code chosen (null for open and for the entries made from the state a
// group had before the history was kept), Note the text written (null when
// none), ChangedBy the username ("" for the CLI and those entries).
type StateChangeDTO struct {
	State     string  `json:"state"`
	Reason    *string `json:"reason"`
	Note      *string `json:"note"`
	ChangedBy string  `json:"changed_by"`
	ChangedAt string  `json:"changed_at"`
}

// toStateChangeDTOs converts a state history (newest first).
func toStateChangeDTOs(history []*models.GroupStateChange) []StateChangeDTO {
	out := make([]StateChangeDTO, 0, len(history))
	for _, h := range history {
		out = append(out, StateChangeDTO{State: h.State, Reason: nullString(h.Reason), Note: nullString(h.Note),
			ChangedBy: h.ChangedBy, ChangedAt: timeString(h.ChangedAt)})
	}
	return out
}

// nullInt converts a nullable integer (nil when NULL).
func nullInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	n := v.Int64
	return &n
}

// UserDTO is a user as shown to the Web UI.
type UserDTO struct {
	ID          int64   `json:"id"`
	Username    string  `json:"username"`
	DisplayName string  `json:"display_name"`
	Email       string  `json:"email"`
	Language    string  `json:"language"` // ja | en
	Timezone    string  `json:"timezone"` // IANA name used to display times to this user
	Theme       string  `json:"theme"`    // auto | light | dark
	Role        string  `json:"role"`
	CreatedAt   string  `json:"created_at"`
	LastLoginAt *string `json:"last_login_at"`
}

func toUserDTO(u *models.User) UserDTO {
	return UserDTO{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Email: u.Email, Language: u.Language, Timezone: u.Timezone, Theme: u.Theme, Role: u.Role,
		CreatedAt: timeString(u.CreatedAt), LastLoginAt: nullTimeString(u.LastLoginAt)}
}

// TokenDTO is an API token without its secret value.
type TokenDTO struct {
	ID         int64   `json:"id"`
	Identifier string  `json:"identifier"`
	Name       string  `json:"name"`
	IsDefault  bool    `json:"is_default"`
	ExpiresAt  *string `json:"expires_at"`
	CreatedAt  string  `json:"created_at"`
}

func toTokenDTO(t *models.Token) TokenDTO {
	return TokenDTO{ID: t.ID, Identifier: t.Identifier, Name: t.Name, IsDefault: t.IsDefault,
		ExpiresAt: nullTimeString(t.ExpiresAt), CreatedAt: timeString(t.CreatedAt)}
}

// MailboxStatsDTO summarizes the index of a mailbox. Groups counts the
// groups of the actionable Alerts list only (excluded groups are not
// counted); Unclassified is the number of messages the grouping phase has
// not processed yet; TargetMessages is the number of messages MailCare
// handles as its targets (mailengine.CountTargetMessages) and JunkMessages
// the number of junk mails (mailengine.CountJunkMessages; deleted from the
// server like the targets, counted apart).
type MailboxStatsDTO struct {
	Messages       int                `json:"messages"`
	Bounces        int                `json:"bounces"`
	Unclassified   int                `json:"unclassified"`
	TargetMessages int                `json:"target_messages"`
	JunkMessages   int                `json:"junk_messages"`
	Groups         models.GroupCounts `json:"groups"`
}

// MailboxDTO is a mailbox without its password. The connection settings
// (host, port, security, username, folder), the fetch ranges, the server
// retention and the SMTP connection (host, port, security, username,
// whether a password is stored; the host is one of the sending sources,
// which the settings show to administrators only as well) are shown to
// administrators only; redactMailboxDTO blanks them for other users. Whether
// the send check is on is shown to every user.
type MailboxDTO struct {
	ID             int64  `json:"id"`
	Address        string `json:"address"`
	DisplayName    string `json:"display_name"`
	ImapHost       string `json:"imap_host"`
	ImapPort       int    `json:"imap_port"`
	ImapSecurity   string `json:"imap_security"`
	ImapUsername   string `json:"imap_username"`
	Folder         string `json:"folder"`
	Enabled        bool   `json:"enabled"`
	InitialDays    int    `json:"initial_days"`
	RecentDays     int    `json:"recent_days"`
	ServerKeepDays int    `json:"server_keep_days"` // 0 = the mails stay on the server
	SmtpHost       string `json:"smtp_host"`        // "" = not set
	// The send check and, while it is on, the rest of the SMTP connection
	// of smtp_host the probe mails are sent through (0 / "" while off; the
	// security shows its default then). The password is never returned,
	// only whether one is stored.
	ProbeEnabled    bool             `json:"probe_enabled"` // the send check
	SmtpPort        int              `json:"smtp_port"`
	SmtpSecurity    string           `json:"smtp_security"`
	SmtpUsername    string           `json:"smtp_username"`
	SmtpPasswordSet bool             `json:"smtp_password_set"`
	LastFetchedAt   *string          `json:"last_fetched_at"`
	LastFetchError  string           `json:"last_fetch_error"` // "" = the last fetch succeeded (the UI derives never / ok / error)
	CreatedAt       string           `json:"created_at"`
	UpdatedAt       string           `json:"updated_at"`
	Stats           *MailboxStatsDTO `json:"stats,omitempty"`
}

func toMailboxDTO(mb *models.Mailbox) MailboxDTO {
	return MailboxDTO{
		ID: mb.ID, Address: mb.Address, DisplayName: mb.DisplayName, ImapHost: mb.ImapHost, ImapPort: mb.ImapPort,
		ImapSecurity: mb.ImapSecurity, ImapUsername: mb.ImapUsername, Folder: mb.Folder, Enabled: mb.Enabled,
		InitialDays: mb.InitialDays, RecentDays: mb.RecentDays, ServerKeepDays: mb.ServerKeepDays,
		SmtpHost:     mb.SmtpHost,
		ProbeEnabled: mb.ProbeEnabled, SmtpPort: mb.SmtpPort, SmtpSecurity: orDefaultStr(mb.SmtpSecurity, modules.DefaultSMTPSecurity),
		SmtpUsername: mb.SmtpUsername, SmtpPasswordSet: mb.SmtpPasswordEnc != "",
		LastFetchedAt:  nullTimeString(mb.LastFetchedAt),
		LastFetchError: mb.LastFetchError,
		CreatedAt:      timeString(mb.CreatedAt), UpdatedAt: timeString(mb.UpdatedAt),
	}
}

// mailboxDTOFor converts a mailbox for the given user: administrators get
// every field, other users get the connection settings, fetch ranges,
// retentions and the SMTP connection blanked (empty strings, zeros and
// false), and the error of the last fetch reduced to "error".
func mailboxDTOFor(mb *models.Mailbox, u *models.User) MailboxDTO {
	dto := toMailboxDTO(mb)
	if u == nil || u.Role != modules.RoleAdmin {
		redactMailboxDTO(&dto)
	}
	return dto
}

// redactMailboxDTO blanks the fields reserved for administrators.
func redactMailboxDTO(dto *MailboxDTO) {
	dto.ImapHost, dto.ImapPort, dto.ImapSecurity, dto.ImapUsername, dto.Folder = "", 0, "", "", ""
	dto.InitialDays, dto.RecentDays, dto.ServerKeepDays = 0, 0, 0
	dto.SmtpHost = ""
	// The send check itself (on / off) is operational status and stays.
	dto.SmtpPort, dto.SmtpSecurity, dto.SmtpUsername, dto.SmtpPasswordSet = 0, "", "", false
	// The error text of the last fetch names the IMAP server: only that
	// there was one.
	if dto.LastFetchError != "" {
		dto.LastFetchError = "error"
	}
}

// GroupDTO is a bounce group with the headline of its latest report.
type GroupDTO struct {
	GroupKey           string  `json:"group_key"`
	Category           string  `json:"category"`
	UnitValue          string  `json:"unit_value"`
	Authority          string  `json:"authority"`
	Actionable         bool    `json:"actionable"`
	RecipientDomain    string  `json:"recipient_domain"`
	StatusCode         string  `json:"status_code"`
	DiagnosticTemplate string  `json:"diagnostic_template"`
	Responsible        string  `json:"responsible"`
	MessageCount       int     `json:"message_count"`
	RecipientCount     int     `json:"recipient_count"`
	RemoteIPCount      int     `json:"remote_ip_count"`
	FirstSeen          *string `json:"first_seen"`
	LastSeen           *string `json:"last_seen"`
	State              string  `json:"state"`
	StateUpdatedAt     *string `json:"state_updated_at"`
	// StateReason is the code chosen with the current state (a resolve
	// action or an ignore reason) and StateNote the note written with it;
	// both null while the group is open or when none was given.
	// NeedsRecheck is true for a resolved / ignored group sent back for a
	// re-check.
	StateReason      *string `json:"state_reason"`
	StateNote        *string `json:"state_note"`
	NeedsRecheck     bool    `json:"needs_recheck"`
	NeedsAnalysis    bool    `json:"needs_analysis"`
	ReportSummary    string  `json:"report_summary"`
	ReportSeverity   string  `json:"report_severity"`
	ReportConfidence *string `json:"report_confidence"`
	ReportStatus     string  `json:"report_status"`
	// ReportUnanalyzable is true when the latest analysis failed for good
	// (not by a usage limit or a cancellation): the group is not analyzed
	// again until a bounce of a new pattern arrives.
	ReportUnanalyzable bool `json:"report_unanalyzable"`
}

// toGroupDTO converts a group. completed is the newest completed report (may
// be nil); latest is the newest report of any status (may be nil).
func toGroupDTO(g *models.BounceGroup, completed, latest *models.AgentReport) GroupDTO {
	dto := GroupDTO{
		GroupKey: g.GroupKey, Category: g.Category, UnitValue: g.UnitValue, Authority: g.Authority,
		Actionable: g.Actionable, RecipientDomain: g.RecipientDomain,
		StatusCode: g.StatusCode, DiagnosticTemplate: g.DiagnosticTemplate,
		Responsible: g.Responsible, MessageCount: g.MessageCount, RecipientCount: g.RecipientCount,
		RemoteIPCount: g.RemoteIPCount, FirstSeen: nullTimeString(g.FirstSeen), LastSeen: nullTimeString(g.LastSeen),
		State: g.State, StateUpdatedAt: nullTimeString(g.StateUpdatedAt), StateReason: nullString(g.StateReason),
		StateNote: nullString(g.StateNote), NeedsRecheck: g.NeedsRecheck, NeedsAnalysis: g.NeedsAnalysis,
	}
	if completed != nil {
		dto.ReportSummary = completed.Summary
		dto.ReportSeverity = completed.Severity
		dto.ReportConfidence = stringOrNil(completed.Confidence)
	}
	if latest != nil {
		dto.ReportStatus = latest.Status
		dto.ReportUnanalyzable = latest.Status == "error" && agent.FailureSettles(latest.ErrorMessage)
	} else if completed != nil {
		dto.ReportStatus = completed.Status
	}
	return dto
}

// ReportDTO is an agent report. Confidence, Model and ReasoningEffort are
// null when the agent or the CLI did not tell them, TokensUsed and
// CommandCount when the CLI output did not report them.
type ReportDTO struct {
	ID              int64   `json:"id"`
	GroupKey        string  `json:"group_key"`
	Provider        string  `json:"provider"`
	Status          string  `json:"status"`
	Summary         string  `json:"summary"`
	Responsible     string  `json:"responsible"`
	Severity        string  `json:"severity"`
	Confidence      *string `json:"confidence"`
	ReportMarkdown  string  `json:"report_markdown"`
	ErrorMessage    string  `json:"error_message"`
	MessageCount    int     `json:"message_count"`
	Model           *string `json:"model"`
	ReasoningEffort *string `json:"reasoning_effort"`
	TokensUsed      *int64  `json:"tokens_used"`
	CommandCount    *int64  `json:"command_count"`
	// Unanalyzable is true for a failed run that settled its group (see
	// GroupDTO.ReportUnanalyzable); false for a usage limit or a
	// cancellation, and for every other status.
	Unanalyzable bool `json:"unanalyzable"`
	// UsageLimited is true for a run refused by the agent's usage limit
	// (agent.IsUsageLimitMessage), so the Web UI need not read ErrorMessage.
	UsageLimited bool    `json:"usage_limited"`
	StartedAt    *string `json:"started_at"`
	FinishedAt   *string `json:"finished_at"`
	CreatedAt    string  `json:"created_at"`
}

func toReportDTO(r *models.AgentReport) ReportDTO {
	return ReportDTO{
		ID: r.ID, GroupKey: r.GroupKey, Provider: r.Provider, Status: r.Status, Summary: r.Summary,
		Responsible: r.Responsible, Severity: r.Severity, Confidence: stringOrNil(r.Confidence),
		ReportMarkdown: r.ReportMarkdown, ErrorMessage: r.ErrorMessage, MessageCount: r.MessageCount,
		Model: stringOrNil(r.Model), ReasoningEffort: stringOrNil(r.ReasoningEffort),
		TokensUsed: nullInt(r.TokensUsed), CommandCount: nullInt(r.CommandCount),
		Unanalyzable: r.Status == "error" && agent.FailureSettles(r.ErrorMessage),
		UsageLimited: r.Status == "error" && agent.IsUsageLimitMessage(r.ErrorMessage),
		StartedAt:    nullTimeString(r.StartedAt), FinishedAt: nullTimeString(r.FinishedAt),
		CreatedAt: timeString(r.CreatedAt),
	}
}

// MessageDTO is an indexed message (the system design document (Documents)
// 9.3). Date is never null; TextCount / HTMLCount say how many decoded body
// sections exist; BodySource names the body used for detection ("text",
// "html" or ""); Rule is the name of the detection rule that matched.
type MessageDTO struct {
	ID          int64   `json:"id"`
	MessageKey  string  `json:"message_key"`
	Folder      string  `json:"folder"`
	UIDValidity uint32  `json:"uidvalidity"`
	UID         uint32  `json:"uid"`
	MessageID   string  `json:"message_id"`
	Subject     string  `json:"subject"`
	FromAddress string  `json:"from_address"`
	FromName    string  `json:"from_name"`
	ToAddress   string  `json:"to_address"`
	ToName      string  `json:"to_name"`
	Date        string  `json:"date"`
	ReceivedAt  *string `json:"received_at"`
	Size        int64   `json:"size"`
	TextCount   int     `json:"text_count"`
	HTMLCount   int     `json:"html_count"`
	BodySource  string  `json:"body_source"`
	IsBounce    bool    `json:"is_bounce"`
	BounceKind  string  `json:"bounce_kind"`
	Rule        string  `json:"rule"`
	Classified  bool    `json:"classified"`
	GroupKey    string  `json:"group_key"`
	FetchedAt   string  `json:"fetched_at"`
	// ServerDeletedAt is when MailCare deleted the mail from the IMAP server
	// (the server retention); null while it is there.
	ServerDeletedAt *string `json:"server_deleted_at"`
}

func toMessageDTO(m *models.Message) MessageDTO {
	return MessageDTO{
		ID: m.ID, MessageKey: m.MessageKey, Folder: m.Folder, UIDValidity: m.UIDValidity, UID: m.UID, MessageID: m.MessageID,
		Subject: m.Subject, FromAddress: m.FromAddress, FromName: m.FromName, ToAddress: m.ToAddress, ToName: m.ToName,
		Date: timeString(m.Date), ReceivedAt: nullTimeString(m.ReceivedAt), Size: m.Size, TextCount: m.TextCount,
		HTMLCount: m.HTMLCount, BodySource: m.BodySource, IsBounce: m.IsBounce, BounceKind: m.BounceKind, Rule: m.Rule,
		Classified: m.Classified, GroupKey: m.GroupKey, FetchedAt: timeString(m.FetchedAt),
		ServerDeletedAt: nullTimeString(m.ServerDeletedAt),
	}
}

func toMessageDTOs(list []*models.Message) []MessageDTO {
	out := make([]MessageDTO, 0, len(list))
	for _, m := range list {
		out = append(out, toMessageDTO(m))
	}
	return out
}

// BounceDTO is the extracted detail of a bounce message. Responsible is the
// responsible party of the group the bounce belongs to ("" while ungrouped).
type BounceDTO struct {
	OriginalRecipient  string  `json:"original_recipient"`
	RecipientDomain    string  `json:"recipient_domain"`
	Action             string  `json:"action"`
	StatusCode         string  `json:"status_code"`
	SMTPCode           string  `json:"smtp_code"`
	Diagnostic         string  `json:"diagnostic"`
	DiagnosticTemplate string  `json:"diagnostic_template"`
	RemoteMTA          string  `json:"remote_mta"`
	RemoteIP           string  `json:"remote_ip"`
	ReportingMTA       string  `json:"reporting_mta"`
	OriginalMessageID  string  `json:"original_message_id"`
	OriginalSubject    string  `json:"original_subject"`
	OriginalFrom       string  `json:"original_from"`
	OriginalDate       *string `json:"original_date"`
	Responsible        string  `json:"responsible"`
	// GroupKey is the group the recipient block was filed into ("" when
	// none).
	GroupKey string `json:"group_key"`
}

// toBounceDTO converts a bounce; responsible is taken from its group (the
// caller looks it up, "" when the bounce has no group).
func toBounceDTO(b *models.Bounce, responsible string) *BounceDTO {
	if b == nil {
		return nil
	}
	return &BounceDTO{
		OriginalRecipient: b.Recipient, RecipientDomain: b.RecipientDomain, Action: b.Action,
		StatusCode: b.StatusCode, SMTPCode: b.SMTPCode, Diagnostic: b.Diagnostic, DiagnosticTemplate: b.DiagnosticTemplate,
		RemoteMTA: b.RemoteMTA, RemoteIP: b.RemoteIP, ReportingMTA: b.ReportingMTA, OriginalMessageID: b.OriginalMessageID,
		OriginalSubject: b.OriginalSubject, OriginalFrom: b.OriginalFrom, OriginalDate: nullTimeString(b.OriginalDate),
		Responsible: responsible, GroupKey: b.GroupKey,
	}
}

// JobDTO is a job with its mailbox address resolved. MailboxDeleted marks a
// job whose mailbox was deleted since (mailbox_id null and mailbox_address
// "", like an expansion job; modules.JobOfDeletedMailbox tells them apart).
type JobDTO struct {
	ID             int64   `json:"id"`
	Kind           string  `json:"kind"`
	MailboxID      *int64  `json:"mailbox_id"`
	MailboxAddress string  `json:"mailbox_address"`
	MailboxDeleted bool    `json:"mailbox_deleted"`
	Target         string  `json:"target"`
	Status         string  `json:"status"`
	Progress       string  `json:"progress"`
	Result         string  `json:"result"`
	ErrorMessage   string  `json:"error_message"`
	RequestedBy    string  `json:"requested_by"`
	CreatedAt      string  `json:"created_at"`
	StartedAt      *string `json:"started_at"`
	FinishedAt     *string `json:"finished_at"`
}

func toJobDTO(j *models.Job, addresses map[int64]string) JobDTO {
	dto := JobDTO{
		ID: j.ID, Kind: j.Kind, Target: j.Target, Status: j.Status, Progress: j.Progress, Result: j.Result,
		ErrorMessage: j.ErrorMessage, RequestedBy: j.RequestedBy, CreatedAt: timeString(j.CreatedAt),
		StartedAt: nullTimeString(j.StartedAt), FinishedAt: nullTimeString(j.FinishedAt),
	}
	if j.MailboxID.Valid {
		id := j.MailboxID.Int64
		dto.MailboxID = &id
		dto.MailboxAddress = addresses[id]
	} else {
		dto.MailboxDeleted = modules.JobOfDeletedMailbox(j)
	}
	return dto
}

func toJobDTOs(list []*models.Job, addresses map[int64]string) []JobDTO {
	out := make([]JobDTO, 0, len(list))
	for _, j := range list {
		out = append(out, toJobDTO(j, addresses))
	}
	return out
}

// DashboardDTO aggregates the state of every mailbox.
type DashboardDTO struct {
	Mailboxes []MailboxDTO       `json:"mailboxes"`
	Totals    DashboardTotalsDTO `json:"totals"`
	// BusyMailboxIDs are the mailboxes a sync, fetch, group, reindex,
	// reclassify or cleanup job is queued or running for (every user).
	BusyMailboxIDs []int64 `json:"busy_mailbox_ids"`
	// ActiveJobs and RecentJobs are filled for administrators only.
	ActiveJobs  []JobDTO          `json:"active_jobs"`
	RecentJobs  []JobDTO          `json:"recent_jobs"`
	NextCheckAt *string           `json:"next_check_at"`
	CheckTimes  []string          `json:"check_times"`
	Agent       DashboardAgentDTO `json:"agent"`
	// Probe is the state of the delivery probe (every user).
	Probe ProbeSummaryDTO `json:"probe"`
}

// DashboardTotalsDTO sums the per-mailbox counters (the same ones as the
// cards of Alerts and Mails). OpenGroups counts the open groups of the
// actionable Alerts list, RecheckGroups the resolved and ignored groups
// sent back for a re-check.
type DashboardTotalsDTO struct {
	Mailboxes      int `json:"mailboxes"`
	OpenGroups     int `json:"open_groups"`
	RecheckGroups  int `json:"recheck_groups"`
	Messages       int `json:"messages"`
	TargetMessages int `json:"target_messages"`
	JunkMessages   int `json:"junk_messages"`
	Unclassified   int `json:"unclassified"`
}

// DashboardAgentDTO describes the configured agent.
type DashboardAgentDTO struct {
	Provider  string `json:"provider"`
	Enabled   bool   `json:"enabled"`
	Available bool   `json:"available"`
}

// GroupExportDTO is report.json of a group export (GET
// .../groups/{key}/export): the overview and the statistics the group
// detail and its printable report show, and the index rows of every member
// message with the archive paths of its files.
type GroupExportDTO struct {
	ExportedAt string                   `json:"exported_at"`
	Mailbox    GroupExportMailboxDTO    `json:"mailbox"`
	Group      GroupDTO                 `json:"group"`
	History    []StateChangeDTO         `json:"history"`
	Stats      *models.GroupBounceStats `json:"stats"`
	Messages   []GroupExportMessageDTO  `json:"messages"`
}

// GroupExportMailboxDTO names the mailbox of an exported group.
type GroupExportMailboxDTO struct {
	ID          int64  `json:"id"`
	Address     string `json:"address"`
	DisplayName string `json:"display_name"`
}

// GroupExportMessageDTO is one member message of an exported group: its
// messages row, its bounces rows of the group (one per recipient block
// filed into it; Bounce is the first of them, null for a DMARC report
// mail), the dmarc_records rows of the group it carries (empty for a
// bounce) and the paths of its files inside the archive (the raw .eml, the
// decoded header list and the body sections that exist).
type GroupExportMessageDTO struct {
	Message      MessageDTO        `json:"message"`
	Bounce       *BounceRecordDTO  `json:"bounce"`
	Bounces      []BounceRecordDTO `json:"bounces"`
	DMARCRecords []DMARCRecordDTO  `json:"dmarc_records"`
	Files        []string          `json:"files"`
}

// BounceRecordDTO is a bounces row with every column.
type BounceRecordDTO struct {
	ID                 int64   `json:"id"`
	MessageID          int64   `json:"message_id"`
	RecipientIndex     int     `json:"recipient_index"`
	GroupKey           string  `json:"group_key"`
	Recipient          string  `json:"recipient"`
	RecipientDomain    string  `json:"recipient_domain"`
	Action             string  `json:"action"`
	StatusCode         string  `json:"status_code"`
	SMTPCode           string  `json:"smtp_code"`
	Diagnostic         string  `json:"diagnostic"`
	DiagnosticTemplate string  `json:"diagnostic_template"`
	DiagnosticSource   string  `json:"diagnostic_source"`
	CategoryRule       string  `json:"category_rule"`
	PatternKey         string  `json:"pattern_key"`
	RemoteMTA          string  `json:"remote_mta"`
	RemoteIP           string  `json:"remote_ip"`
	ReportingMTA       string  `json:"reporting_mta"`
	OriginalMessageID  string  `json:"original_message_id"`
	OriginalSubject    string  `json:"original_subject"`
	OriginalFrom       string  `json:"original_from"`
	OriginalDate       *string `json:"original_date"`
}

func toBounceRecordDTO(b *models.Bounce) *BounceRecordDTO {
	if b == nil {
		return nil
	}
	return &BounceRecordDTO{
		ID: b.ID, MessageID: b.MessageID, RecipientIndex: b.RecipientIndex, GroupKey: b.GroupKey, Recipient: b.Recipient,
		RecipientDomain: b.RecipientDomain, Action: b.Action,
		StatusCode: b.StatusCode, SMTPCode: b.SMTPCode, Diagnostic: b.Diagnostic, DiagnosticTemplate: b.DiagnosticTemplate,
		DiagnosticSource: b.DiagnosticSource, CategoryRule: b.CategoryRule, PatternKey: b.PatternKey,
		RemoteMTA: b.RemoteMTA, RemoteIP: b.RemoteIP, ReportingMTA: b.ReportingMTA,
		OriginalMessageID: b.OriginalMessageID, OriginalSubject: b.OriginalSubject, OriginalFrom: b.OriginalFrom,
		OriginalDate: nullTimeString(b.OriginalDate),
	}
}

// DMARCRecordDTO is a dmarc_records row with every column.
type DMARCRecordDTO struct {
	ID                 int64   `json:"id"`
	MessageID          int64   `json:"message_id"`
	GroupKey           string  `json:"group_key"`
	CategoryRule       string  `json:"category_rule"`
	DiagnosticTemplate string  `json:"diagnostic_template"`
	PatternKey         string  `json:"pattern_key"`
	ReportOrg          string  `json:"report_org"`
	ReportID           string  `json:"report_id"`
	BeginAt            *string `json:"begin_at"`
	EndAt              *string `json:"end_at"`
	PolicyDomain       string  `json:"policy_domain"`
	Policy             string  `json:"policy"`
	HeaderFrom         string  `json:"header_from"`
	EnvelopeFrom       string  `json:"envelope_from"`
	SourceIP           string  `json:"source_ip"`
	MessageCount       int     `json:"message_count"`
	Disposition        string  `json:"disposition"`
	DKIMResult         string  `json:"dkim_result"`
	SPFResult          string  `json:"spf_result"`
	DKIMAuth           string  `json:"dkim_auth"`
	SPFAuth            string  `json:"spf_auth"`
}

func toDMARCRecordDTO(r *models.DMARCRecord) DMARCRecordDTO {
	return DMARCRecordDTO{
		ID: r.ID, MessageID: r.MessageID, GroupKey: r.GroupKey, CategoryRule: r.CategoryRule,
		DiagnosticTemplate: r.DiagnosticTemplate, PatternKey: r.PatternKey, ReportOrg: r.ReportOrg, ReportID: r.ReportID,
		BeginAt: nullTimeString(r.BeginAt), EndAt: nullTimeString(r.EndAt), PolicyDomain: r.PolicyDomain,
		Policy: r.Policy, HeaderFrom: r.HeaderFrom, EnvelopeFrom: r.EnvelopeFrom, SourceIP: r.SourceIP,
		MessageCount: r.MessageCount, Disposition: r.Disposition, DKIMResult: r.DKIMResult, SPFResult: r.SPFResult,
		DKIMAuth: r.DKIMAuth, SPFAuth: r.SPFAuth,
	}
}

// orDefaultStr returns v, or def when v is "" (no value saved).
func orDefaultStr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// MessagePartsDTO is the reading of a message for display
// (mailengine.InspectMessage): every MIME entity in tree order and the
// machine-readable parts decoded field by field.
type MessagePartsDTO struct {
	Parts          []MessagePartDTO    `json:"parts"`
	DeliveryStatus *DeliveryStatusDTO  `json:"delivery_status"`
	Original       *OriginalHeadersDTO `json:"original"`
	DMARC          *DMARCReportDTO     `json:"dmarc"`
}

// MessagePartDTO is one MIME entity. Section is the text / HTML section the
// part became (0 for other roles); Text is the content of any other leaf
// that reads as text ("" when binary or blank).
type MessagePartDTO struct {
	Depth       int    `json:"depth"`
	InOriginal  bool   `json:"in_original"`
	ContentType string `json:"content_type"`
	Charset     string `json:"charset"`
	Disposition string `json:"disposition"`
	Filename    string `json:"filename"`
	Size        int    `json:"size"`
	Role        string `json:"role"`
	Section     int    `json:"section"`
	Binary      bool   `json:"binary"`
	Text        string `json:"text"`
	// Extracted is the decompressed document of a zip / gzip DMARC report.
	Extracted string `json:"extracted"`
}

// HeaderFieldDTO is one field as written in the message.
type HeaderFieldDTO struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// DeliveryStatusDTO is the delivery-status part: the per-message fields and
// one field list per recipient block.
type DeliveryStatusDTO struct {
	Message    []HeaderFieldDTO   `json:"message"`
	Recipients [][]HeaderFieldDTO `json:"recipients"`
}

// OriginalHeadersDTO is the header block of the returned original message
// and the media type it came from.
type OriginalHeadersDTO struct {
	Source  string           `json:"source"`
	Headers []HeaderFieldDTO `json:"headers"`
}

// DMARCReportDTO is the DMARC aggregate report a message carries.
type DMARCReportDTO struct {
	OrgName  string                 `json:"org_name"`
	ReportID string                 `json:"report_id"`
	BeginAt  *string                `json:"begin_at"`
	EndAt    *string                `json:"end_at"`
	Domain   string                 `json:"domain"`
	Policy   string                 `json:"policy"`
	Records  []DMARCReportRecordDTO `json:"records"`
}

// DMARCReportRecordDTO is one <record> of a report.
type DMARCReportRecordDTO struct {
	SourceIP     string               `json:"source_ip"`
	Count        int                  `json:"count"`
	Disposition  string               `json:"disposition"`
	DKIM         string               `json:"dkim"`
	SPF          string               `json:"spf"`
	HeaderFrom   string               `json:"header_from"`
	EnvelopeFrom string               `json:"envelope_from"`
	DKIMResults  []DMARCAuthResultDTO `json:"dkim_results"`
	SPFResults   []DMARCAuthResultDTO `json:"spf_results"`
}

// DMARCAuthResultDTO is one auth_results entry (Scope is the DKIM selector
// or the SPF scope).
type DMARCAuthResultDTO struct {
	Domain string `json:"domain"`
	Result string `json:"result"`
	Scope  string `json:"scope"`
}

func toHeaderFieldDTOs(fields []mailengine.HeaderField) []HeaderFieldDTO {
	out := make([]HeaderFieldDTO, 0, len(fields))
	for _, f := range fields {
		out = append(out, HeaderFieldDTO{Name: f.Name, Value: f.Value})
	}
	return out
}

func toDMARCAuthResultDTOs(list []mailengine.DMARCAuthResult) []DMARCAuthResultDTO {
	out := make([]DMARCAuthResultDTO, 0, len(list))
	for _, a := range list {
		out = append(out, DMARCAuthResultDTO{Domain: a.Domain, Result: a.Result, Scope: a.Scope})
	}
	return out
}

func toMessagePartsDTO(mp *mailengine.MessageParts) MessagePartsDTO {
	dto := MessagePartsDTO{Parts: make([]MessagePartDTO, 0, len(mp.Parts))}
	for _, p := range mp.Parts {
		dto.Parts = append(dto.Parts, MessagePartDTO{
			Depth: p.Depth, InOriginal: p.InOriginal, ContentType: p.ContentType, Charset: p.Charset,
			Disposition: p.Disposition, Filename: p.Filename, Size: p.Size, Role: p.Role, Section: p.Section,
			Binary: p.Binary, Text: p.Text, Extracted: p.Extracted,
		})
	}
	if ds := mp.DeliveryStatus; ds != nil {
		d := &DeliveryStatusDTO{Message: toHeaderFieldDTOs(ds.Message), Recipients: make([][]HeaderFieldDTO, 0, len(ds.Recipients))}
		for _, r := range ds.Recipients {
			d.Recipients = append(d.Recipients, toHeaderFieldDTOs(r))
		}
		dto.DeliveryStatus = d
	}
	if o := mp.Original; o != nil {
		dto.Original = &OriginalHeadersDTO{Source: o.Source, Headers: toHeaderFieldDTOs(o.Headers)}
	}
	if r := mp.DMARC; r != nil {
		d := &DMARCReportDTO{
			OrgName: r.OrgName, ReportID: r.ReportID, Domain: r.Domain, Policy: r.Policy,
			Records: make([]DMARCReportRecordDTO, 0, len(r.Records)),
		}
		if !r.Begin.IsZero() {
			d.BeginAt = stringOrNil(timeString(r.Begin))
		}
		if !r.End.IsZero() {
			d.EndAt = stringOrNil(timeString(r.End))
		}
		for _, rec := range r.Records {
			d.Records = append(d.Records, DMARCReportRecordDTO{
				SourceIP: rec.SourceIP, Count: rec.Count, Disposition: rec.Disposition, DKIM: rec.DKIM, SPF: rec.SPF,
				HeaderFrom: rec.HeaderFrom, EnvelopeFrom: rec.EnvelopeFrom,
				DKIMResults: toDMARCAuthResultDTOs(rec.DKIMResults), SPFResults: toDMARCAuthResultDTOs(rec.SPFResults),
			})
		}
		dto.DMARC = d
	}
	return dto
}
