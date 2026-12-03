package modules

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"mailcare/app/models"
	"time"
)

// --- mailbox commands ---

// MailboxCmd groups the mailbox subcommands.
type MailboxCmd struct {
	Add    MailboxAddCmd    `cmd:"" help:"Register a mail address (IMAP account)"`
	List   MailboxListCmd   `cmd:"" help:"List mail addresses"`
	Show   MailboxShowCmd   `cmd:"" help:"Show a mail address"`
	Update MailboxUpdateCmd `cmd:"" help:"Update a mail address"`
	Delete MailboxDeleteCmd `cmd:"" help:"Delete a mail address"`
	Test   MailboxTestCmd   `cmd:"" help:"Test the IMAP connection of a mail address"`
}

// mailboxRow renders a mailbox for JSON output.
func mailboxRow(mb *models.Mailbox) map[string]interface{} {
	return map[string]interface{}{
		"id": mb.ID, "address": mb.Address, "display_name": mb.DisplayName, "imap_host": mb.ImapHost,
		"imap_port": mb.ImapPort, "imap_security": mb.ImapSecurity, "imap_username": mb.ImapUsername,
		"folder": mb.Folder, "enabled": mb.Enabled, "initial_days": mb.InitialDays, "recent_days": mb.RecentDays,
		"server_keep_days": mb.ServerKeepDays, "smtp_host": mb.SmtpHost,
		"probe_enabled": mb.ProbeEnabled, "smtp_port": mb.SmtpPort, "smtp_security": mb.SmtpSecurity,
		"smtp_username": mb.SmtpUsername, "smtp_password_set": mb.SmtpPasswordEnc != "",
		"last_fetched_at": rfc3339OrNull(mb.LastFetchedAt), "last_fetch_error": mb.LastFetchError,
	}
}

// imapEndpoint renders the IMAP host and port of a mailbox as "host:port"
// (an IPv6 literal is bracketed: "[::1]:993").
func imapEndpoint(mb *models.Mailbox) string {
	return net.JoinHostPort(mb.ImapHost, strconv.Itoa(mb.ImapPort))
}

// serverKeepLabel renders the server retention ("60 days", "never delete").
func serverKeepLabel(days int) string {
	if days <= 0 {
		return "never delete"
	}
	return keepDaysLabel(time.Duration(days) * 24 * time.Hour)
}

func printMailbox(mb *models.Mailbox) {
	fmt.Printf("id:            %d\n", mb.ID)
	fmt.Printf("address:       %s\n", mb.Address)
	fmt.Printf("display name:  %s\n", mb.DisplayName)
	fmt.Printf("imap:          %s (%s)\n", imapEndpoint(mb), mb.ImapSecurity)
	fmt.Printf("username:      %s\n", mb.ImapUsername)
	fmt.Printf("folder:        %s\n", mb.Folder)
	fmt.Printf("enabled:       %v\n", mb.Enabled)
	fmt.Printf("initial days:  %d\n", mb.InitialDays)
	fmt.Printf("recent days:   %d\n", mb.RecentDays)
	fmt.Printf("server keep:   %s\n", serverKeepLabel(mb.ServerKeepDays))
	smtpHost := mb.SmtpHost
	if smtpHost == "" {
		smtpHost = "(not set)"
	}
	fmt.Printf("smtp host:     %s\n", smtpHost)
	if mb.ProbeEnabled {
		conn := fmt.Sprintf("on: port %d (%s)", mb.SmtpPort, mb.SmtpSecurity)
		if mb.SmtpUsername != "" {
			conn += " as " + mb.SmtpUsername
		}
		fmt.Printf("send check:    %s\n", conn)
	} else {
		fmt.Printf("send check:    off\n")
	}
	fmt.Printf("last fetch:    %s (%s)\n", formatNullTime(mb.LastFetchedAt), fetchStatus(mb))
	if mb.LastFetchError != "" {
		fmt.Printf("last error:    %s\n", mb.LastFetchError)
	}
}

// MailboxAddCmd registers a mailbox.
type MailboxAddCmd struct {
	Address     string `help:"Mail address" required:""`
	Host        string `help:"IMAP host" required:""`
	Port        int    `help:"IMAP port (default: ${default_imap_port})" default:"0"`
	Security    string `help:"Connection security" enum:"ssl,starttls,none" default:"ssl"`
	Username    string `help:"IMAP username" required:""`
	Password    string `help:"IMAP password (prompted when omitted)"`
	Folder      string `help:"IMAP folder" default:"INBOX"`
	InitialDays int    `help:"Days to look back on the first check (default: ${default_initial_days})" name:"initial-days" default:"0"`
	RecentDays  int    `help:"Days to look back on later checks (default: ${default_recent_days})" name:"recent-days" default:"0"`
	// ServerKeepDays: -1 = the default.
	ServerKeepDays int    `help:"Days (from the mail's date) a classified notice (recognized with certainty: not by subject or display name alone, not an auto-generated message) or junk mail stays on the IMAP server before the daily cleanup deletes it there, at most mail_keep_days; 0 = never (default: ${default_server_keep_days}, or mail_keep_days when shorter)" name:"server-keep-days" default:"-1"`
	SmtpHost       string `help:"Host name of the SMTP server that sends the mail of this address, as it names itself in the Received headers it adds (one of the sending sources; with --probe on the probe mails are sent through it; not the server of the notification mails; default: not set)" name:"smtp-host"`
	DisplayName    string `help:"Display name" name:"display-name"`
	Disabled       bool   `help:"Register as disabled (not checked automatically)"`
	smtpConnectionFlags
}

// smtpConnectionFlags are the flags of the send check of a mailbox: on, the
// probe mails of the address are sent through --smtp-host with the other
// flags (the port is required, the authentication optional); off, the host
// only serves the judgement of the sending sources.
type smtpConnectionFlags struct {
	Probe           string  `help:"Send check: on sends probe mails through the SMTP server (needs --smtp-host and --smtp-port), off does not (default on add: off; on update: unchanged)" name:"probe" enum:",on,off" default:""`
	SMTPPort        int     `help:"Port of the SMTP server for the send check (required with --probe on, e.g. ${default_smtp_port})" name:"smtp-port" default:"0"`
	SMTPSecurity    string  `help:"Connection security of the SMTP server (default: starttls)" name:"smtp-security" enum:",ssl,starttls,none" default:""`
	SMTPUsername    *string `help:"Username of the SMTP server (\"\" = no authentication)" name:"smtp-username"`
	SMTPPassword    string  `help:"Password of the SMTP server (a value given here is visible in the shell history and the process list: prefer --ask-smtp-password)" name:"smtp-password"`
	AskSMTPPassword bool    `help:"Prompt for the password of the SMTP server (hidden on a terminal; a line on piped input)" name:"ask-smtp-password"`
}

// errSMTPFlagsWithoutProbe refuses SMTP connection flags for a mailbox whose
// send check ends up off (they would be dropped silently).
var errSMTPFlagsWithoutProbe = NewExitError(ExitArgument,
	"--smtp-port, --smtp-security, --smtp-username, --smtp-password and --ask-smtp-password need the send check on (--probe on)")

// warnPlaintextSMTP warns on stderr when the send check of a mailbox logs in
// to its SMTP server without encryption (security none).
func warnPlaintextSMTP(mb *models.Mailbox) {
	if mb.ProbeEnabled && mb.SmtpSecurity == IMAPSecurityNone && mb.SmtpUsername != "" {
		warnPlaintextCredentials("the SMTP server of " + mb.Address)
	}
}

// warnPlaintextCredentials warns on stderr that credentials go to a server
// without encryption.
func warnPlaintextCredentials(what string) {
	fmt.Fprintf(os.Stderr, "Warning: %s is reached without encryption (security none): the username and password travel in plain text.\n", what)
}

// apply copies the given flags onto an input. creating is true for mailbox
// add, which prompts for the SMTP password when the send check is on with a
// username and no password is given. The SMTP connection flags are refused
// when the send check ends up off.
func (f *smtpConnectionFlags) apply(in *MailboxInput, creating bool) error {
	if f.Probe != "" {
		on := f.Probe == "on"
		in.ProbeEnabled = &on
	}
	connFlags := f.SMTPPort != 0 || f.SMTPSecurity != "" || f.SMTPUsername != nil || f.SMTPPassword != "" || f.AskSMTPPassword
	if connFlags && (in.ProbeEnabled == nil || !*in.ProbeEnabled) {
		return errSMTPFlagsWithoutProbe
	}
	if f.SMTPPort != 0 {
		in.SmtpPort = f.SMTPPort
	}
	if f.SMTPSecurity != "" {
		in.SmtpSecurity = f.SMTPSecurity
	}
	if f.SMTPUsername != nil {
		in.SmtpUsername = *f.SMTPUsername
	}
	switch {
	case f.SMTPPassword != "":
		in.SmtpPassword = f.SMTPPassword
	case f.AskSMTPPassword || (creating && in.ProbeEnabled != nil && *in.ProbeEnabled && strings.TrimSpace(in.SmtpUsername) != ""):
		password, err := promptPassword("SMTP password")
		if err != nil {
			return err
		}
		in.SmtpPassword = password
	}
	return nil
}

func (c *MailboxAddCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	key, err := loadKeyForCLI(db)
	if err != nil {
		return err
	}
	password := c.Password
	if password == "" {
		if password, err = promptPassword("IMAP password"); err != nil {
			return err
		}
	}
	enabled := !c.Disabled
	in := &MailboxInput{
		Address: c.Address, DisplayName: c.DisplayName, ImapHost: c.Host, ImapPort: c.Port, ImapSecurity: c.Security,
		ImapUsername: c.Username, ImapPassword: password, Folder: c.Folder, Enabled: &enabled,
		InitialDays: c.InitialDays, RecentDays: c.RecentDays,
	}
	if c.ServerKeepDays != -1 {
		in.ServerKeepDays = &c.ServerKeepDays
	}
	if c.SmtpHost != "" {
		in.SmtpHost = &c.SmtpHost
	}
	if err := c.smtpConnectionFlags.apply(in, true); err != nil {
		return err
	}
	mb, err := CreateMailbox(db, key, in)
	if err != nil {
		return NewExitError(ExitArgument, err.Error())
	}
	fmt.Printf("Registered mailbox %q (id %d)\n", mb.Address, mb.ID)
	warnPlaintextSMTP(mb)
	fmt.Print("Testing the IMAP connection... ")
	ctx, cancel := signalContext()
	defer cancel()
	if err := TestMailboxConnection(ctx, db, key, MailboxInputFrom(mb)); err != nil {
		fmt.Println("failed")
		fmt.Fprintf(os.Stderr, "Warning: %v\n", err)
		fmt.Printf("Fix the settings with: %s mailbox update %s ...\n", AppName, mb.Address)
		return nil
	}
	fmt.Println("ok")
	return nil
}

// MailboxListCmd lists mailboxes.
type MailboxListCmd struct {
	JSON bool `help:"Output as JSON"`
}

func (c *MailboxListCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	mailboxes, err := models.ListMailboxes(db)
	if err != nil {
		return NewExitError(ExitGeneral, err.Error())
	}
	if c.JSON {
		out := make([]map[string]interface{}, 0, len(mailboxes))
		for _, mb := range mailboxes {
			out = append(out, mailboxRow(mb))
		}
		printJSON(out)
		return nil
	}
	if len(mailboxes) == 0 {
		fmt.Printf("No mailboxes. Register one with: %s mailbox add --address <address> --host <imap host> --username <user>\n", AppName)
		return nil
	}
	fmt.Printf("%-5s %-32s %-28s %-8s %-20s %s\n", "ID", "ADDRESS", "IMAP", "ENABLED", "LAST FETCH", "STATUS")
	for _, mb := range mailboxes {
		fmt.Printf("%-5d %-32s %-28s %-8v %-20s %s\n", mb.ID, mb.Address, clip(imapEndpoint(mb), 28), mb.Enabled, formatNullTime(mb.LastFetchedAt), fetchStatus(mb))
	}
	return nil
}

// fetchStatus derives never / ok / error from the last fetch of a mailbox.
func fetchStatus(mb *models.Mailbox) string {
	switch {
	case !mb.LastFetchedAt.Valid:
		return "never"
	case mb.LastFetchError != "":
		return "error"
	}
	return "ok"
}

// MailboxShowCmd shows one mailbox.
type MailboxShowCmd struct {
	Address string `arg:"" help:"Mail address"`
	JSON    bool   `help:"Output as JSON"`
}

func (c *MailboxShowCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	mb, err := findMailbox(db, c.Address)
	if err != nil {
		return err
	}
	if c.JSON {
		printJSON(mailboxRow(mb))
		return nil
	}
	printMailbox(mb)
	return nil
}

// MailboxUpdateCmd updates the given fields of a mailbox.
type MailboxUpdateCmd struct {
	Address     string `arg:"" help:"Mail address"`
	NewAddress  string `help:"New mail address" name:"new-address"`
	Host        string `help:"IMAP host"`
	Port        int    `help:"IMAP port" default:"0"`
	Security    string `help:"Connection security" enum:",ssl,starttls,none" default:""`
	Username    string `help:"IMAP username"`
	Password    string `help:"IMAP password"`
	AskPassword bool   `help:"Prompt for a new IMAP password" name:"ask-password"`
	Folder      string `help:"IMAP folder"`
	InitialDays int    `help:"Days to look back on the first check" name:"initial-days" default:"0"`
	RecentDays  int    `help:"Days to look back on later checks" name:"recent-days" default:"0"`
	// ServerKeepDays: -1 = unchanged.
	ServerKeepDays int `help:"Days (from the mail's date) a classified notice (recognized with certainty: not by subject or display name alone, not an auto-generated message) or junk mail stays on the IMAP server before the daily cleanup deletes it there, at most mail_keep_days; 0 = never" name:"server-keep-days" default:"-1"`
	// SmtpHost: nil = unchanged, "" clears it.
	SmtpHost    *string `help:"Host name of the SMTP server that sends the mail of this address, as it names itself in the Received headers it adds (not the server of the notification mails; \"\" clears it, which needs --probe off)" name:"smtp-host"`
	DisplayName string  `help:"Display name" name:"display-name"`
	Enabled     bool    `help:"Enable the mailbox"`
	Disabled    bool    `help:"Disable the mailbox"`
	smtpConnectionFlags
}

func (c *MailboxUpdateCmd) Run() error {
	if c.Enabled && c.Disabled {
		return NewExitError(ExitArgument, "--enabled and --disabled are mutually exclusive")
	}
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	key, err := loadKeyForCLI(db)
	if err != nil {
		return err
	}
	mailsRoot, agentRoot, err := dataRootsForCLI()
	if err != nil {
		return err
	}
	mb, err := findMailbox(db, c.Address)
	if err != nil {
		return err
	}
	in := MailboxInputFrom(mb)
	if c.NewAddress != "" {
		in.Address = c.NewAddress
	}
	if c.Host != "" {
		in.ImapHost = c.Host
	}
	if c.Port != 0 {
		in.ImapPort = c.Port
	}
	if c.Security != "" {
		in.ImapSecurity = c.Security
	}
	if c.Username != "" {
		in.ImapUsername = c.Username
	}
	if c.Password != "" {
		in.ImapPassword = c.Password
	} else if c.AskPassword {
		if in.ImapPassword, err = promptPassword("IMAP password"); err != nil {
			return err
		}
	}
	if c.Folder != "" {
		in.Folder = c.Folder
	}
	if c.InitialDays != 0 {
		in.InitialDays = c.InitialDays
	}
	if c.RecentDays != 0 {
		in.RecentDays = c.RecentDays
	}
	if c.ServerKeepDays != -1 {
		in.ServerKeepDays = &c.ServerKeepDays
	}
	if c.SmtpHost != nil {
		in.SmtpHost = c.SmtpHost
	}
	if err := c.smtpConnectionFlags.apply(in, false); err != nil {
		return err
	}
	if c.DisplayName != "" {
		in.DisplayName = c.DisplayName
	}
	if c.Enabled || c.Disabled {
		enabled := c.Enabled
		in.Enabled = &enabled
	}
	if err := UpdateMailbox(db, key, mailsRoot, agentRoot, mb, in); err != nil {
		if errors.Is(err, ErrMailboxBusy) {
			return NewExitError(ExitExec, err.Error())
		}
		if errors.Is(err, ErrPasswordRequired) {
			return NewExitErrorf(ExitArgument, "%s (pass --password or --ask-password)", err)
		}
		if errors.Is(err, ErrSMTPConnectionPasswordRequired) || errors.Is(err, errSMTPPasswordRequired) {
			return NewExitErrorf(ExitArgument, "%s (pass --ask-smtp-password or --smtp-password)", err)
		}
		return NewExitError(ExitArgument, err.Error())
	}
	fmt.Printf("Updated mailbox %q\n", mb.Address)
	warnPlaintextSMTP(mb)
	return nil
}

// MailboxDeleteCmd deletes a mailbox.
type MailboxDeleteCmd struct {
	Address  string `arg:"" help:"Mail address"`
	Yes      bool   `short:"y" help:"Skip confirmation"`
	KeepData bool   `help:"Keep the raw mail files, the index and the agent workspaces" name:"keep-data"`
}

func (c *MailboxDeleteCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	mailsRoot, agentRoot, err := dataRootsForCLI()
	if err != nil {
		return err
	}
	mb, err := findMailbox(db, c.Address)
	if err != nil {
		return err
	}
	what := "and its mail data"
	if c.KeepData {
		what = "(keeping its mail data)"
	}
	if !c.Yes && !confirm(fmt.Sprintf("Delete mailbox %q %s? [y/N]: ", mb.Address, what)) {
		fmt.Println("Cancelled")
		return nil
	}
	if err := DeleteMailbox(db, mailsRoot, agentRoot, mb, c.KeepData); err != nil {
		if errors.Is(err, ErrMailboxBusy) {
			return NewExitError(ExitExec, err.Error())
		}
		return NewExitError(ExitGeneral, err.Error())
	}
	fmt.Printf("Deleted mailbox %q\n", mb.Address)
	return nil
}

// MailboxTestCmd tests the IMAP connection of a stored mailbox.
type MailboxTestCmd struct {
	Address string `arg:"" help:"Mail address"`
}

func (c *MailboxTestCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	key, err := loadKeyForCLI(db)
	if err != nil {
		return err
	}
	mb, err := findMailbox(db, c.Address)
	if err != nil {
		return err
	}
	fmt.Printf("Testing the IMAP connection of %s (%s, %s)... ", mb.Address, imapEndpoint(mb), mb.ImapSecurity)
	ctx, cancel := signalContext()
	defer cancel()
	if err := TestMailboxConnection(ctx, db, key, MailboxInputFrom(mb)); err != nil {
		fmt.Println("failed")
		return NewExitError(ExitExec, err.Error())
	}
	fmt.Println("ok")
	return nil
}
