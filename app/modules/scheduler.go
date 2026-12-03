package modules

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"mailcare/app/models"
	"mailcare/app/modules/agent"
)

// Scheduler queues a sync job for every enabled mailbox at each configured
// check time (HH:MM, local wall clock), a notify job at each notification
// time of a notification day (NotifyDue), one
// cleanup job (every mailbox) a day at the cleanup time (CleanupDue; the
// date of the occurrence is recorded in the cleanup_last_run_date setting so
// a restart does not repeat it and an occurrence missed while the server was
// down is caught up at start), and the analysis of the waiting groups once the agent's usage
// limit is over (queueAnalysisAfterLimit), and the delivery probe: a
// probe_send job at each probe send time and a probe_check job once the
// next arrival check is due (queueProbe). It re-reads the settings on every tick so a change takes
// effect immediately, and it never fires the same time twice within one
// minute.
type Scheduler struct {
	db  *sql.DB
	jm  *JobManager
	now func() time.Time

	mu           sync.Mutex
	lastTick     time.Time
	lastFired    map[string]string // HH:MM -> "YYYY-MM-DD HH:MM" of the last firing
	notifyFired  map[string]string // notification HH:MM -> "YYYY-MM-DD HH:MM" of the last firing
	cleanupFired string            // "YYYY-MM-DD" of the last cleanup occurrence queued by this process
	probeFired   map[string]string // probe send HH:MM -> "YYYY-MM-DD HH:MM" of the last firing
	cancel       context.CancelFunc
	wg           sync.WaitGroup
}

// NewScheduler creates a scheduler that submits jobs through jm.
func NewScheduler(db *sql.DB, jm *JobManager) *Scheduler {
	return &Scheduler{db: db, jm: jm, now: time.Now, lastFired: map[string]string{}, notifyFired: map[string]string{}, probeFired: map[string]string{}}
}

// Start launches the ticking goroutine. Check and notify times that already
// passed today do not fire retroactively; the daily cleanup is queued at
// once when its latest occurrence was not queued yet (the server was down at
// the cleanup time).
func (s *Scheduler) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	s.lastTick = s.now()
	s.queueCleanupIfDue(s.lastTick)
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(SchedulerTick)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.Tick()
			}
		}
	}()
}

// Stop halts the scheduler.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	s.wg.Wait()
}

// Tick evaluates the check times, the notification times and the daily
// cleanup once: every configured check time that arrived since the previous
// tick queues one sync job (mailbox NULL: expanded into one child per enabled
// mailbox by the job manager), the notification times due (one or more)
// queue one notify job, and
// the first tick at or after the cleanup time of a day queues one cleanup
// job (mailbox NULL: one child per mailbox, disabled ones included). A job
// that could do nothing is not queued (no error, no log line): no sync
// without an enabled mailbox, no notify without the SMTP server or a
// selected recipient with an email address.
func (s *Scheduler) Tick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	last := s.lastTick
	s.lastTick = now
	if due := dueCheckTimes(last, now, ResolveCheckTimes(s.db), s.lastFired); len(due) > 0 {
		for _, key := range due {
			s.lastFired[key.time] = key.minute
		}
		if s.hasEnabledMailbox() {
			s.enqueue(JobKindSync)
		}
	}
	s.queueCleanupIfDue(now)
	s.queueProbe(last, now)
	settings, err := ResolveNotificationSettings(s.db, nil)
	if err != nil {
		slog.Error(fmt.Sprintf("scheduler: failed to read the notification settings: %v", err))
		return
	}
	if due := NotifyDue(last, now, settings, s.notifyFired); len(due) > 0 {
		for _, key := range due {
			s.notifyFired[key.time] = key.minute
		}
		if s.notifyReachesSomeone(settings) {
			s.enqueue(JobKindNotify)
		}
	}
	s.queueAnalysisAfterLimit(now)
}

// hasEnabledMailbox reports whether a sync over every mailbox has one to
// process (runExpansion takes the enabled ones). The caller holds s.mu.
func (s *Scheduler) hasEnabledMailbox() bool {
	mailboxes, err := models.ListMailboxes(s.db)
	if err != nil {
		slog.Error(fmt.Sprintf("scheduler: failed to list the mailboxes: %v", err))
		return false
	}
	for _, mb := range mailboxes {
		if mb.Enabled {
			return true
		}
	}
	return false
}

// notifyReachesSomeone reports whether a notify job could send: the SMTP
// server is set and a selected recipient has an email address. The caller
// holds s.mu.
func (s *Scheduler) notifyReachesSomeone(settings *NotificationSettings) bool {
	if !settings.SMTP.Configured() {
		return false
	}
	_, addresses, err := NotificationRecipients(s.db, settings)
	if err != nil {
		slog.Error(fmt.Sprintf("scheduler: failed to read the notification recipients: %v", err))
		return false
	}
	return len(addresses) > 0
}

// queueAnalysisAfterLimit queues the analysis of the groups waiting for it
// (analyze, mailbox NULL: one child per mailbox) once the recorded end of the
// agent's usage limit is AgentLimitResumeMargin behind, and removes the
// record. With the automatic analysis switched off, the CLI missing or no
// mailbox, only the record goes. The caller holds s.mu.
func (s *Scheduler) queueAnalysisAfterLimit(now time.Time) {
	until, limited := ResolveAgentLimitedUntil(s.db)
	if !limited || now.Before(until.Add(AgentLimitResumeMargin)) {
		return
	}
	if ResolveAgentEnabled(s.db) && agent.ProviderAvailable(ResolveAgentProvider(s.db)) && s.hasMailbox() {
		if !s.enqueue(JobKindAnalyze) {
			return // try again on the next tick
		}
	}
	if err := SetAgentLimitedUntil(s.db, time.Time{}); err != nil {
		slog.Warn(fmt.Sprintf("scheduler: failed to clear the usage limit record: %v", err))
	}
}

// hasMailbox reports whether any mailbox exists. The caller holds s.mu.
func (s *Scheduler) hasMailbox() bool {
	mailboxes, err := models.ListMailboxes(s.db)
	if err != nil {
		slog.Error(fmt.Sprintf("scheduler: failed to list the mailboxes: %v", err))
		return false
	}
	return len(mailboxes) > 0
}

// queueProbe queues the probe send when a probe send time arrived (target:
// its "YYYY-MM-DD HH:MM") and otherwise the arrival check once the recorded
// next check time has come and no probe_send is queued or running (each send
// schedules the next check, which covers the mails of the earlier sends too;
// the check re-reads the time when it starts, runProbe). Nothing is queued
// while the probe is switched off or not set up. A send time passes without
// a send while no mailbox sends probe mails, and a due check without open
// probe mails is not queued: its schedule and a run of failed checks are
// cleared as such a check would (ClearProbeCheck). Send times that passed
// while the server was down are not sent afterwards. The caller holds s.mu.
func (s *Scheduler) queueProbe(last, now time.Time) {
	ps, err := ResolveProbeSettings(s.db, nil)
	if err != nil {
		slog.Error(fmt.Sprintf("scheduler: failed to read the probe settings: %v", err))
		return
	}
	if !ps.Enabled || !ps.Configured() {
		return
	}
	if due, ok := ProbeSendDue(last, now, ps.SendTimes, s.probeFired); ok {
		s.probeFired[due.time] = due.minute
		if n, err := ProbeParticipantCount(s.db); err != nil {
			slog.Error(fmt.Sprintf("scheduler: failed to list the mailboxes: %v", err))
		} else if n > 0 {
			s.enqueueTarget(JobKindProbeSend, due.minute)
			return
		}
	}
	if ps.NextCheckAt.Valid && !now.Before(ps.NextCheckAt.Time) {
		// A running or waiting send moves the check (it schedules the next
		// one), so none is queued meanwhile.
		if sending, err := models.HasActiveJobOfKind(s.db, JobKindProbeSend); err != nil || sending {
			return
		}
		// A check already queued or running covers it (no log line every
		// tick until it ends).
		if checking, err := models.HasActiveJobOfKind(s.db, JobKindProbeCheck); err != nil || checking {
			return
		}
		open, err := models.CountOpenProbeMails(s.db)
		switch {
		case err != nil:
			slog.Warn(fmt.Sprintf("scheduler: failed to count the open probe mails: %v", err))
		case open == 0:
			if err := ClearProbeCheck(s.db); err != nil {
				slog.Warn(fmt.Sprintf("scheduler: failed to clear the arrival check: %v", err))
			}
		default:
			s.enqueue(JobKindProbeCheck)
		}
	}
}

// queueCleanupIfDue queues the daily cleanup when CleanupDue says so and
// records the date of the occurrence (settings cleanup_last_run_date). The
// caller holds s.mu.
func (s *Scheduler) queueCleanupIfDue(now time.Time) {
	date, due := CleanupDue(now, ResolveCleanupTime(s.db), models.GetSetting(s.db, SettingCleanupLastRunDate), s.cleanupFired)
	if !due {
		return
	}
	if !s.enqueue(JobKindCleanup) {
		return
	}
	s.cleanupFired = date
	if err := withSettingsLock(func() error { return models.SetSetting(s.db, SettingCleanupLastRunDate, date) }); err != nil {
		slog.Error(fmt.Sprintf("scheduler: failed to record the cleanup date: %v", err))
	}
}

// enqueue queues one job of a kind without a mailbox on behalf of the
// scheduler and logs the outcome. It reports whether such a job is now
// queued or running (false when the queue could not be reached).
func (s *Scheduler) enqueue(kind string) bool {
	return s.enqueueTarget(kind, "")
}

// enqueueTarget is enqueue with a job target.
func (s *Scheduler) enqueueTarget(kind, target string) bool {
	job, created, err := s.jm.Enqueue(kind, 0, target, RequestedByScheduler)
	switch {
	case err != nil:
		slog.Error(fmt.Sprintf("scheduler: failed to queue the %s job: %v", kind, err))
		return false
	case created:
		slog.Info(fmt.Sprintf("scheduler: queued %s job #%d", kind, job.ID))
	default:
		slog.Info(fmt.Sprintf("scheduler: %s job #%d is already %s", kind, job.ID, job.Status))
	}
	return true
}

// CleanupDue decides whether the scheduler should queue the daily cleanup at
// now. The latest occurrence of cleanupTime (HH:MM, local wall clock) at or
// before now is due when its date is later than the date of the last queued
// occurrence (lastRun, the cleanup_last_run_date setting, "" = never) and
// this process did not queue it yet (fired). It returns the date to record
// ("YYYY-MM-DD"). An invalid cleanupTime counts as DefaultCleanupTime. A
// lastRun later than today (recorded while the clock was ahead) is ignored,
// so that it cannot hold the cleanup back until that date.
func CleanupDue(now time.Time, cleanupTime, lastRun, fired string) (string, bool) {
	now = now.In(time.Local)
	h, m, ok := parseClock(cleanupTime)
	if !ok {
		h, m, _ = parseClock(DefaultCleanupTime)
	}
	occ := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.Local)
	if occ.After(now) {
		occ = occ.AddDate(0, 0, -1)
	}
	date := occ.Format("2006-01-02")
	if lastRun > now.Format("2006-01-02") {
		lastRun = ""
	}
	// YYYY-MM-DD compares in date order; "" (never) is before every date.
	if date <= lastRun || date == fired {
		return "", false
	}
	return date, true
}

// parseClock splits a normalized "HH:MM" time into hour and minute.
func parseClock(t string) (hour, minute int, ok bool) {
	hh, mm, found := strings.Cut(t, ":")
	if !found {
		return 0, 0, false
	}
	h, err1 := strconv.Atoi(hh)
	m, err2 := strconv.Atoi(mm)
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, 0, false
	}
	return h, m, true
}

// NextCheckAt returns the next scheduled check (false when no time is set).
func (s *Scheduler) NextCheckAt() (time.Time, bool) {
	return NextCheckAt(s.now(), ResolveCheckTimes(s.db))
}

type dueTime struct {
	time   string    // HH:MM
	minute string    // the occurrence, "2006-01-02 15:04"
	at     time.Time // the occurrence
}

// dueCheckTimes returns the check times whose occurrence lies in (last, now]
// and was not fired for that minute yet. Both today's and yesterday's
// occurrence are considered so a tick spanning midnight is not missed.
func dueCheckTimes(last, now time.Time, times []string, fired map[string]string) []dueTime {
	now = now.In(time.Local)
	var due []dueTime
	for _, t := range times {
		hh, mm, ok := strings.Cut(t, ":")
		if !ok {
			continue
		}
		h, err1 := strconv.Atoi(hh)
		m, err2 := strconv.Atoi(mm)
		if err1 != nil || err2 != nil {
			continue
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.Local)
		for _, occ := range []time.Time{today.AddDate(0, 0, -1), today} {
			if !occ.After(last) || occ.After(now) {
				continue
			}
			minute := occ.Format("2006-01-02 15:04")
			if fired[t] == minute {
				continue
			}
			due = append(due, dueTime{time: t, minute: minute, at: occ})
		}
	}
	return due
}
