package modules

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	"mailcare/app/models"
	"mailcare/app/modules/wording"
)

// --- job-running commands (sync / fetch / group / reindex / reclassify / analyze / notify / cleanup / jobs) ---

// jobSpec is one job to run or submit.
type jobSpec struct {
	kind      string
	mailboxID int64
	address   string // for display; "" = every mailbox (expansion job)
	target    string
}

func (s jobSpec) label() string {
	label := s.kind
	if s.address != "" {
		label += " " + s.address
	}
	if s.target != "" {
		label += " " + s.target
	}
	return label
}

// echoProgress prints a progress line to stdout.
func echoProgress(line string) {
	fmt.Println("  " + line)
}

// runJobs runs the specs: through the running server when one answers on
// the control port and serves this process's data directory (waiting for
// completion when wait is true), otherwise in this process. A server that
// answers but serves another data directory is left alone (the mailbox ids
// of the specs were resolved in the database of this process and would mean other
// mailboxes there), and the specs run in this process just as when no server
// runs. A server of this data directory that refuses the control token of
// this process stops the command instead (running the jobs here would work
// on the same data). It returns a non-nil error when any job failed.
func runJobs(db *sql.DB, specs []jobSpec, wait bool) error {
	// A job that cannot do anything now is refused before anything is
	// queued (the server refuses it as well).
	for _, spec := range specs {
		if err := ManualJobRefusal(db, spec.kind, time.Now()); err != nil {
			if _, refused := wording.As(err); refused {
				return NewExitError(ExitConfig, err.Error())
			}
			return NewExitError(ExitGeneral, err.Error())
		}
	}
	port := ResolveWebPort(db, 0)
	dataDir, err := DataDir()
	if err != nil {
		return NewExitErrorf(ExitFileIO, "%s", err)
	}
	ctx, cancel := signalContext()
	defer cancel()
	failed := 0
	server := LocalServer(port)
	if server != nil && server.RefusedOwnDir {
		// The server of this data directory runs, but this command cannot
		// talk to it: running the jobs here would touch the same data.
		return NewExitErrorf(ExitExec, "the server on port %d serves this data directory but refused the control token of this command: run it as the OS user of the service with the same --data-dir, or restart the server", port)
	}
	if server != nil && !server.ServesDataDir(dataDir) {
		fmt.Printf("A server is running on port %d for another data directory; running in this process.\n", port)
		server = nil
	}
	if server != nil {
		fmt.Printf("Server is running on port %d; submitting to it.\n", port)
		for _, spec := range specs {
			job, created, err := SubmitJobToServer(port, JobRequest{Kind: spec.kind, MailboxID: spec.mailboxID, Target: spec.target})
			if err != nil {
				return NewExitError(ExitExec, err.Error())
			}
			if created {
				fmt.Printf("Queued job #%d (%s)\n", job.ID, spec.label())
			} else {
				fmt.Printf("Job #%d (%s) is already %s\n", job.ID, spec.label(), job.Status)
			}
			if !wait {
				continue
			}
			n, err := waitForJobTree(ctx, db, port, job.ID)
			if err != nil {
				if ctx.Err() != nil {
					fmt.Println("Stopped waiting; the jobs keep running on the server.")
					return NewExitError(ExitGeneral, "interrupted")
				}
				return NewExitError(ExitExec, err.Error())
			}
			failed += n
		}
	} else {
		jm, err := newCLIJobManager(db)
		if err != nil {
			return err
		}
		for _, spec := range specs {
			fmt.Printf("Running %s in this process...\n", spec.label())
			job, err := jm.RunJobInline(ctx, spec.kind, spec.mailboxID, spec.target, RequestedByCLI, echoProgress)
			if err != nil && job == nil {
				return NewExitError(ExitArgument, err.Error())
			}
			if err != nil && ctx.Err() != nil {
				return NewExitError(ExitGeneral, "interrupted")
			}
			if err != nil && job.Status == JobStatusQueued {
				return NewExitError(ExitArgument, err.Error())
			}
			if !printJobOutcome(job.ID, job.Status, job.Result, job.ErrorMessage) {
				failed++
			}
			failed += reportFollowUps(db, job.ID)
		}
	}
	if failed > 0 {
		return NewExitErrorf(ExitExec, "%d job(s) failed", failed)
	}
	return nil
}

// waitForJobTree waits for a job submitted to the server and then for the
// jobs it caused (the children of an expansion job and the follow-up
// analysis, recognizable by their parent id), printing the progress and
// outcome of each. It returns the number of failed jobs.
func waitForJobTree(ctx context.Context, db *sql.DB, port int, id int64) (int, error) {
	failed := 0
	final, err := WaitForJob(ctx, port, id, echoProgress)
	if err != nil {
		return failed, err
	}
	if !printJobOutcome(final.ID, final.Status, final.Result, final.ErrorMessage) {
		failed++
	}
	waited := map[int64]bool{id: true}
	for {
		next, err := nextFollowUp(db, waited)
		if err != nil {
			return failed, err
		}
		if next == nil {
			return failed, nil
		}
		waited[next.ID] = true
		fmt.Printf("--- job #%d (%s)\n", next.ID, jobLabel(db, next))
		final, err := WaitForJob(ctx, port, next.ID, echoProgress)
		if err != nil {
			return failed, err
		}
		if !printJobOutcome(final.ID, final.Status, final.Result, final.ErrorMessage) {
			failed++
		}
	}
}

// nextFollowUp returns the oldest job caused by one of the jobs in tree
// (children and follow-ups, recognized by their parent id) that was not
// waited for yet (nil when there is none).
func nextFollowUp(db *sql.DB, tree map[int64]bool) (*models.Job, error) {
	jobs, err := models.ListJobs(db, 500)
	if err != nil {
		return nil, err
	}
	var next *models.Job
	for _, j := range jobs {
		if tree[j.ID] || !tree[j.ParentID] {
			continue
		}
		if next == nil || j.ID < next.ID {
			next = j
		}
	}
	return next, nil
}

// reportFollowUps prints the outcome of the jobs an inline run executed
// after the first one (children and follow-ups; their progress was echoed
// while they ran) and returns how many failed.
func reportFollowUps(db *sql.DB, firstID int64) int {
	jobs, err := models.ListJobs(db, 500)
	if err != nil {
		return 0
	}
	failed := 0
	tree := map[int64]bool{firstID: true}
	for i := len(jobs) - 1; i >= 0; i-- {
		j := jobs[i]
		if !tree[j.ParentID] {
			continue
		}
		tree[j.ID] = true
		if j.Status == JobStatusQueued {
			continue
		}
		if !printJobOutcome(j.ID, j.Status, j.Result, j.ErrorMessage) {
			failed++
		}
	}
	return failed
}

// deletedMailboxLabel stands for the address of a job whose mailbox was
// deleted since (JobOfDeletedMailbox); allMailboxesLabel for an expansion
// job, which never had one.
const (
	deletedMailboxLabel = "(deleted mailbox)"
	allMailboxesLabel   = "(all)"
)

// jobLabel renders "kind address target" for a job.
func jobLabel(db *sql.DB, j *models.Job) string {
	label := j.Kind
	if j.MailboxID.Valid {
		if mb, err := models.GetMailboxByID(db, j.MailboxID.Int64); err == nil {
			label += " " + mb.Address
		}
	} else if JobOfDeletedMailbox(j) {
		label += " " + deletedMailboxLabel
	}
	if j.Target != "" {
		label += " " + j.Target
	}
	return label
}

// printJobOutcome prints the final state of a job and reports success: a
// finished job on stdout, a canceled or failed one on stderr.
func printJobOutcome(id int64, status, result, errMsg string) bool {
	switch status {
	case JobStatusDone:
		if result == "" {
			result = "done"
		}
		fmt.Printf("Job #%d done: %s\n", id, result)
		return true
	case JobStatusCanceled:
		fmt.Fprintf(os.Stderr, "Job #%d was canceled\n", id)
		return false
	default:
		if result != "" {
			fmt.Fprintf(os.Stderr, "Job #%d %s: %s\n", id, status, result)
		} else {
			fmt.Fprintf(os.Stderr, "Job #%d %s\n", id, status)
		}
		if errMsg != "" {
			fmt.Fprintf(os.Stderr, "Error: %s\n", errMsg)
		}
		return false
	}
}

// specsForAddresses builds one spec per address, or a single expansion spec
// (every mailbox) when no address is given. Every spec carries target.
func specsForAddresses(db *sql.DB, kind, target string, addresses []string) ([]jobSpec, error) {
	if len(addresses) == 0 {
		return []jobSpec{{kind: kind, target: target}}, nil
	}
	var specs []jobSpec
	for _, a := range addresses {
		mb, err := findMailbox(db, a)
		if err != nil {
			return nil, err
		}
		specs = append(specs, jobSpec{kind: kind, mailboxID: mb.ID, address: mb.Address, target: target})
	}
	return specs, nil
}

// runKindForAddresses opens the database and runs kind (with target) for
// the addresses.
func runKindForAddresses(kind, target string, addresses []string, wait bool) error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	specs, err := specsForAddresses(db, kind, target, addresses)
	if err != nil {
		return err
	}
	return runJobs(db, specs, wait)
}

// SyncCmd fetches new mail, groups the bounces and queues the analysis.
type SyncCmd struct {
	Addresses []string `arg:"" optional:"" help:"Mail addresses (default: every enabled address)"`
	Wait      bool     `help:"When submitted to a running server, wait for completion and show progress"`
	AllTime   bool     `name:"all-time" help:"Search the whole folder instead of the fetch window (initial / recent days, never before the mail retention)"`
}

func (c *SyncCmd) Run() error {
	return runKindForAddresses(JobKindSync, fetchTarget(c.AllTime), c.Addresses, c.Wait)
}

// FetchCmd downloads new mail without grouping it.
type FetchCmd struct {
	Addresses []string `arg:"" optional:"" help:"Mail addresses (default: every enabled address)"`
	AllTime   bool     `name:"all-time" help:"Search the whole folder instead of the fetch window (initial / recent days, never before the mail retention)"`
}

func (c *FetchCmd) Run() error {
	return runKindForAddresses(JobKindFetch, fetchTarget(c.AllTime), c.Addresses, true)
}

// fetchTarget maps the --all-time flag to the sync / fetch job target.
func fetchTarget(allTime bool) string {
	if allTime {
		return FetchAllTimeTarget
	}
	return ""
}

// GroupCmd runs the grouping phase: classifies and groups the mail not
// grouped yet, then queues the analysis. The detail of one group is shown by
// "groups ADDRESS KEY" (cli_groups.go).
type GroupCmd struct {
	Addresses []string `arg:"" optional:"" help:"Mail addresses (default: every address)"`
}

func (c *GroupCmd) Run() error {
	return runKindForAddresses(JobKindGroup, "", c.Addresses, true)
}

// ReindexCmd rebuilds the index from the raw files.
type ReindexCmd struct {
	Addresses []string `arg:"" optional:"" help:"Mail addresses (default: every address)"`
}

func (c *ReindexCmd) Run() error {
	return runKindForAddresses(JobKindReindex, "", c.Addresses, true)
}

// ReclassifyCmd re-runs bounce detection and grouping over every mail.
type ReclassifyCmd struct {
	Addresses []string `arg:"" optional:"" help:"Mail addresses (default: every address)"`
}

func (c *ReclassifyCmd) Run() error {
	return runKindForAddresses(JobKindReclassify, "", c.Addresses, true)
}

// AnalyzeCmd runs the agent over bounce groups.
type AnalyzeCmd struct {
	Address string `arg:"" optional:"" help:"Mail address (default: every address)"`
	Group   string `help:"Analyze only this group key"`
	All     bool   `help:"Analyze every actionable group, not only those flagged for analysis"`
}

func (c *AnalyzeCmd) Run() error {
	if c.Group != "" && c.All {
		return NewExitError(ExitArgument, "--group and --all are mutually exclusive")
	}
	if c.Group != "" && c.Address == "" {
		return NewExitError(ExitArgument, "--group requires a mail address")
	}
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	target := ""
	if c.All {
		target = analyzeAllTarget
	} else if c.Group != "" {
		target = strings.TrimSpace(c.Group)
	}
	spec := jobSpec{kind: JobKindAnalyze, target: target}
	if c.Address != "" {
		mb, err := findMailbox(db, c.Address)
		if err != nil {
			return err
		}
		spec.mailboxID, spec.address = mb.ID, mb.Address
	}
	return runJobs(db, []jobSpec{spec}, true)
}

// CleanupCmd applies the retentions now (what the scheduler does once a day
// at cleanup_time): deletes the notices classified with certain evidence
// and the junk mails (mailengine.serverDeletionRules) past the server
// retention from the IMAP server, then removes the mails older than
// mail_keep_days, the stale temporary files, the agent run directories older
// than agent_keep_days and the jobs finished more than 30 days ago.
type CleanupCmd struct {
	Addresses []string `arg:"" optional:"" help:"Mail addresses (default: every address)"`
	Wait      bool     `help:"When submitted to a running server, wait for completion and show progress"`
}

func (c *CleanupCmd) Run() error {
	return runKindForAddresses(JobKindCleanup, "", c.Addresses, c.Wait)
}

// NotifyCmd sends the notification mail now, or a test mail that only
// proves the SMTP settings. Like the other job commands it goes through the
// running server when there is one.
type NotifyCmd struct {
	Test bool   `help:"Send a short SMTP test mail instead of the notification"`
	To   string `help:"Recipient of the test mail (default: every notification recipient that has an address)" placeholder:"ADDRESS"`
}

func (c *NotifyCmd) Run() error {
	if c.To != "" && !c.Test {
		return NewExitError(ExitArgument, "--to requires --test")
	}
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	if !c.Test {
		return runJobs(db, []jobSpec{{kind: JobKindNotify}}, true)
	}
	var addresses []string
	if c.To != "" {
		address, err := NormalizeEmail(c.To)
		if err != nil || address == "" {
			return NewExitErrorf(ExitArgument, "invalid --to address %q", c.To)
		}
		addresses = []string{address}
	} else {
		settings, err := ResolveNotificationSettings(db, nil)
		if err != nil {
			return NewExitError(ExitConfig, err.Error())
		}
		if _, addresses, err = NotificationRecipients(db, settings); err != nil {
			return NewExitError(ExitGeneral, err.Error())
		}
		if len(addresses) == 0 {
			return NewExitError(ExitArgument, "no notification recipient has an email address; pass --to ADDRESS")
		}
	}
	specs := make([]jobSpec, 0, len(addresses))
	for _, a := range addresses {
		specs = append(specs, jobSpec{kind: JobKindNotify, target: NotifyTestTarget(a)})
	}
	return runJobs(db, specs, true)
}

// ProbeCmd groups the delivery probe subcommands: "probe send" sends a
// probe mail from every participating mailbox now and "probe check" looks
// for the missing ones on the probe server now. Like the other job
// commands they go through the running server when there is one.
type ProbeCmd struct {
	Send  ProbeSendCmd  `cmd:"" help:"Send a probe mail now from every enabled mailbox with the send check on"`
	Check ProbeCheckCmd `cmd:"" help:"Look for the probe mails not arrived yet on the probe server now"`
}

// ProbeSendCmd queues a probe_send job (recorded without a send time).
type ProbeSendCmd struct{}

func (c *ProbeSendCmd) Run() error { return runProbeJob(JobKindProbeSend) }

// ProbeCheckCmd queues a probe_check job.
type ProbeCheckCmd struct{}

func (c *ProbeCheckCmd) Run() error { return runProbeJob(JobKindProbeCheck) }

func runProbeJob(kind string) error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	return runJobs(db, []jobSpec{{kind: kind}}, true)
}

// JobsCmd groups the job history subcommands: "jobs" (the default
// subcommand, list) shows the history and "jobs cancel ID" cancels a queued
// job.
type JobsCmd struct {
	List   JobsListCmd   `cmd:"" default:"withargs" help:"Show the job history"`
	Cancel JobsCancelCmd `cmd:"" help:"Cancel a queued job (a running job cannot be stopped)"`
}

// JobsListCmd lists the job history.
type JobsListCmd struct {
	Limit int  `help:"Number of jobs to show" default:"20"`
	JSON  bool `help:"Output as JSON"`
}

func (c *JobsListCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	jobs, err := models.ListJobs(db, c.Limit)
	if err != nil {
		return NewExitError(ExitGeneral, err.Error())
	}
	mailboxes, err := models.ListMailboxes(db)
	if err != nil {
		return NewExitError(ExitGeneral, err.Error())
	}
	addresses := map[int64]string{}
	for _, mb := range mailboxes {
		addresses[mb.ID] = mb.Address
	}
	addressOf := func(j *models.Job) string {
		if !j.MailboxID.Valid {
			if JobOfDeletedMailbox(j) {
				return deletedMailboxLabel
			}
			return allMailboxesLabel
		}
		if a, ok := addresses[j.MailboxID.Int64]; ok {
			return a
		}
		return fmt.Sprintf("#%d (deleted)", j.MailboxID.Int64)
	}
	if c.JSON {
		out := make([]map[string]interface{}, 0, len(jobs))
		for _, j := range jobs {
			var mailboxID interface{}
			if j.MailboxID.Valid {
				mailboxID = j.MailboxID.Int64
			}
			var parentID interface{}
			if j.ParentID != 0 {
				parentID = j.ParentID
			}
			out = append(out, map[string]interface{}{
				"id": j.ID, "kind": j.Kind, "mailbox_id": mailboxID, "mailbox_address": addressOf(j), "target": j.Target,
				"parent_id": parentID, "status": j.Status, "progress": j.Progress, "result": j.Result, "error_message": j.ErrorMessage,
				"requested_by": j.RequestedBy, "created_at": j.CreatedAt.UTC().Format(time.RFC3339),
				"started_at": rfc3339OrNull(j.StartedAt), "finished_at": rfc3339OrNull(j.FinishedAt),
			})
		}
		printJSON(out)
		return nil
	}
	if len(jobs) == 0 {
		fmt.Println("No jobs.")
		return nil
	}
	fmt.Printf("%-6s %-10s %-32s %-9s %-20s %s\n", "ID", "KIND", "MAILBOX", "STATUS", "CREATED", "RESULT / ERROR")
	for _, j := range jobs {
		outcome := j.Result
		if j.ErrorMessage != "" {
			outcome = "error: " + j.ErrorMessage
		}
		fmt.Printf("%-6d %-10s %-32s %-9s %-20s %s\n", j.ID, j.Kind, clip(addressOf(j), 32), j.Status,
			j.CreatedAt.Local().Format(cliTimeFmt), clip(outcome, 60))
	}
	return nil
}

// JobsCancelCmd cancels a queued job ("jobs cancel ID"): the same change as
// the Web UI's cancel. A job that is not queued any more (running or
// finished) is reported with ExitExec.
type JobsCancelCmd struct {
	ID int64 `arg:"" help:"Job id"`
}

func (c *JobsCancelCmd) Run() error {
	db, err := openDBForCLI()
	if err != nil {
		return err
	}
	defer db.Close()
	job, err := models.GetJobByID(db, c.ID)
	if err == sql.ErrNoRows {
		return NewExitErrorf(ExitArgument, "job #%d not found", c.ID)
	}
	if err != nil {
		return NewExitError(ExitGeneral, err.Error())
	}
	changed, err := models.CancelQueuedJob(db, job.ID)
	if err != nil {
		return NewExitError(ExitGeneral, err.Error())
	}
	if !changed {
		return NewExitErrorf(ExitExec, "job #%d is %s; only queued jobs can be canceled", job.ID, job.Status)
	}
	fmt.Printf("Canceled job #%d (%s)\n", job.ID, jobLabel(db, job))
	return nil
}
