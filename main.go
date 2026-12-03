package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	// The IANA time zone database is built into the binary, so the users'
	// time zones load the same on every OS (a minimal container or a Windows
	// machine may have no zoneinfo installed).
	_ "time/tzdata"

	"mailcare/app/models"
	"mailcare/app/modules"
	"mailcare/app/modules/dbschema"
	_ "mailcare/app/workers" // registers modules.StartServer via init()

	"github.com/alecthomas/kong"
)

// version is injected at release time via -ldflags "-X main.version=...".
var version = "dev"

// CLI defines the top-level command structure. Startup parameter parsing lives
// here; the commands themselves are implemented in app/modules/cli_*.go.
type CLI struct {
	DataDir string `help:"Data directory (default: <executable dir>/data)" name:"data-dir" type:"path" placeholder:"DIR"`

	Service    modules.ServiceCmd    `cmd:"" help:"Start, stop or inspect the Web server"`
	User       modules.UserCmd       `cmd:"" help:"Manage users"`
	Token      modules.TokenCmd      `cmd:"" help:"Manage API tokens (reserved for the future API)"`
	Mailbox    modules.MailboxCmd    `cmd:"" help:"Manage monitored mail addresses"`
	Sync       modules.SyncCmd       `cmd:"" help:"Fetch new mail, group the bounces and queue the analysis"`
	Fetch      modules.FetchCmd      `cmd:"" help:"Fetch new mail only (no grouping)"`
	Group      modules.GroupCmd      `cmd:"" help:"Group the mail not grouped yet (no fetch)"`
	Reindex    modules.ReindexCmd    `cmd:"" help:"Rebuild the mail index from the raw files"`
	Reclassify modules.ReclassifyCmd `cmd:"" help:"Re-run bounce detection and grouping over every mail"`
	Analyze    modules.AnalyzeCmd    `cmd:"" help:"Run the agent analysis over bounce groups"`
	Notify     modules.NotifyCmd     `cmd:"" help:"Send the alert notification mail now, or an SMTP test mail (--test)"`
	Probe      modules.ProbeCmd      `cmd:"" help:"Delivery probe: send the probe mails (probe send) or check their arrival (probe check) now"`
	Cleanup    modules.CleanupCmd    `cmd:"" help:"Apply the retentions now: delete old notices and junk mails from the IMAP server, remove old mails, temporary files, agent workspaces and job history (runs daily on the server at cleanup_time)"`
	Groups     modules.GroupsCmd     `cmd:"" help:"List the bounce groups of a mail address, show one group (ADDRESS KEY) or change its state (set-state)"`
	Schedule   modules.ScheduleCmd   `cmd:"" help:"Show or set the daily check times"`
	Settings   modules.SettingsCmd   `cmd:"" help:"Show or change settings"`
	Jobs       modules.JobsCmd       `cmd:"" help:"Show the job history, or cancel a queued job (cancel ID)"`
	Version    VersionCmd            `cmd:"" help:"Show version"`
}

// VersionCmd prints the version.
type VersionCmd struct{}

func (v *VersionCmd) Run() error {
	fmt.Println(version)
	return nil
}

func main() {
	// Wire the binary-embedded files (embed.go) into the packages that read them.
	embedded, subErr := fs.Sub(embeddedFS, "embedded")
	if subErr != nil {
		panic(subErr) // the directory is embedded at build time
	}
	modules.FrontendFS = frontendFS
	modules.EmbeddedFS = embedded
	dbschema.FS = embedded
	modules.AppVersion = version

	var cli CLI
	ctx := kong.Parse(&cli, kongOptions()...)
	modules.SetDataDir(cli.DataDir)
	out := modules.InstallOutput(jsonRequested(ctx))

	err := ctx.Run()
	if err != nil {
		var exitErr *modules.ExitError
		if errors.As(err, &exitErr) {
			out.Error(exitErr.Message)
			os.Exit(exitErr.Code)
		}
		out.Error(err.Error())
		os.Exit(modules.ExitGeneral)
	}
}

// kongOptions configures the command-line parser.
func kongOptions() []kong.Option {
	return []kong.Option{
		kong.Name(modules.AppName),
		kong.Description("MailCare: collects bounce mail from IMAP accounts, bundles similar bounces and explains what to do about them."),
		kong.UsageOnError(),
		// kong exits with 80 on a usage error; map it to the documented
		// argument error code (help output keeps exit 0).
		kong.Exit(func(code int) {
			if code != 0 {
				code = modules.ExitArgument
			}
			os.Exit(code)
		}),
		kong.ConfigureHelp(kong.HelpOptions{Compact: true}),
		// Defaults are referenced from constants so help text never drifts.
		kong.Vars{
			"default_web_listen":       modules.DefaultWebListenAddr,
			"default_web_port":         strconv.Itoa(modules.DefaultWebPort),
			"default_imap_port":        strconv.Itoa(modules.DefaultIMAPPort),
			"default_initial_days":     strconv.Itoa(modules.DefaultInitialDays),
			"default_server_keep_days": strconv.Itoa(modules.DefaultServerKeepDays),
			"default_smtp_port":        strconv.Itoa(modules.DefaultSMTPPort),
			"default_recent_days":      strconv.Itoa(modules.DefaultRecentDays),
			"default_workers":          strconv.Itoa(modules.DefaultWorkers),
			"max_workers":              strconv.Itoa(modules.MaxWorkers),
			"default_mail_keep_days":   strconv.Itoa(modules.DefaultMailKeepDays),
			"min_mail_keep_days":       strconv.Itoa(modules.MinMailKeepDays),
			"max_mail_keep_days":       strconv.Itoa(modules.MaxMailKeepDays),
			"default_timezone":         models.DefaultTimezone,
			"default_language":         models.DefaultLanguage,
			"default_theme":            models.DefaultTheme,
		},
	}
}

// jsonRequested reports whether the parsed command was given --json: its
// logs and errors are then written as JSON (modules.Output).
func jsonRequested(ctx *kong.Context) bool {
	for _, flag := range ctx.Flags() {
		if flag.Name == "json" {
			on, _ := ctx.FlagValue(flag).(bool)
			return on
		}
	}
	return false
}
