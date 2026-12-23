package agent

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RateLimitOutcome says whether a run was refused because of a usage or rate
// limit and, when the CLI said so, when to retry (free text such as
// "7:22 PM" or "3 hours"; "" when unknown).
type RateLimitOutcome struct {
	Limited    bool
	RetryAfter string
}

// ErrorMessage renders the outcome as the error_message stored on the report
// ("usage limit reached (retry after 7:22 PM)"). Empty when not limited.
func (o RateLimitOutcome) ErrorMessage() string {
	if !o.Limited {
		return ""
	}
	if o.RetryAfter == "" {
		return usageLimitPrefix
	}
	return usageLimitPrefix + " (retry after " + o.RetryAfter + ")"
}

// usageLimitPrefix starts every ErrorMessage of a limited run.
const usageLimitPrefix = "usage limit reached"

// IsUsageLimitMessage reports whether a report error message says the run
// was refused by a usage or rate limit (RateLimitOutcome.ErrorMessage).
func IsUsageLimitMessage(msg string) bool {
	return strings.HasPrefix(msg, usageLimitPrefix)
}

// canceledPrefix starts the error message of a run stopped by its caller.
const canceledPrefix = "analysis canceled"

// CanceledMessage is the error message of a run stopped from outside for the
// given reason ("analysis canceled: interrupted by a server restart"); like
// every cancellation it does not settle the group (FailureSettles).
func CanceledMessage(reason string) string {
	return canceledPrefix + ": " + reason
}

// FailureSettles reports whether a failed run with this error message
// settled its group, i.e. the group is unanalyzable as it is and is not
// analyzed again until a bounce of a new pattern arrives: every failure
// except a usage limit and a cancellation (those leave the group waiting).
func FailureSettles(errMsg string) bool {
	return !IsUsageLimitMessage(errMsg) && !strings.HasPrefix(errMsg, canceledPrefix)
}

// RateLimitDetector is an optional Provider extension. A provider whose CLI
// reports usage limits in a known way implements it, looking only at what the
// CLI itself says: the output also holds text of the analyzed mail, and a
// bounce often speaks of a rate limit or a full quota. Every other provider is
// checked with the generic markers (DetectRateLimitMarkers).
//
// A refusal that passes without a change to the mail counts as a limit: a
// used-up allowance, credit or budget, and a server that is out of capacity.
type RateLimitDetector interface {
	DetectRateLimit(out string) RateLimitOutcome
}

// rateLimitMarkers are lower-case substrings that, in a run that produced no
// usable report, mean the CLI was refused by a usage or rate limit. They are
// matched against the transcript with the echoed prompt removed, so wording
// from the prompt (a rate_limited category, a diagnostic text) cannot trigger
// them.
var rateLimitMarkers = []string{
	"usage limit",
	"usage_limit",
	"rate limit",
	"rate-limit",
	"too many requests",
	"you've hit your",
	"you have hit your",
	"reached your usage",
	"quota exceeded",
	"insufficient_quota",
	"try again at",
}

// http429 matches a status code 429 on a line that also talks about an error
// or a status, so a bare number elsewhere (session ids, times) is ignored.
var http429 = regexp.MustCompile(`(?i)\b429\b`)

// retryAfterRe captures the retry time the CLI announces ("try again at
// 7:22 PM.", "resets in 3 hours", "retry after 15 minutes").
var retryAfterRe = regexp.MustCompile(`(?i)(?:try again|retry|resets?|available again)\s+(?:at|after|in|on)\s+([^.\n]+?)(?:\.(?:\s|$)|\s*$)`)

// DetectRateLimitMarkers is the generic detection used for providers without
// a RateLimitDetector: any marker on any line, or a 429 on an error/status
// line, means the run was limited.
func DetectRateLimitMarkers(out string) RateLimitOutcome {
	for _, line := range strings.Split(out, "\n") {
		if hasRateLimitMarker(line) {
			return RateLimitOutcome{Limited: true, RetryAfter: retryAfterText(out)}
		}
	}
	return RateLimitOutcome{}
}

// hasRateLimitMarker reports whether a line carries one of rateLimitMarkers,
// or a status code 429 next to a word about an error or a status.
func hasRateLimitMarker(line string) bool {
	return containsAny(line, rateLimitMarkers) ||
		http429.MatchString(line) && containsAny(line, []string{"error", "status", "http"})
}

// containsAny reports whether text contains one of the lower-case substrings,
// ignoring case and reading a typographic apostrophe as a plain one.
func containsAny(text string, subs []string) bool {
	low := strings.ReplaceAll(strings.ToLower(text), "\u2019", "'")
	for _, sub := range subs {
		if strings.Contains(low, sub) {
			return true
		}
	}
	return false
}

// detectLimitLines returns the outcome of the lines of out in which refusal
// finds the message of a limit, with the first retry time such a message
// names.
func detectLimitLines(out string, refusal func(line string) (msg string, ok bool)) RateLimitOutcome {
	var res RateLimitOutcome
	for _, line := range strings.Split(out, "\n") {
		msg, ok := refusal(strings.TrimSpace(line))
		if !ok {
			continue
		}
		res.Limited = true
		if res.RetryAfter = limitRetryText(msg); res.RetryAfter != "" {
			break
		}
	}
	return res
}

// retryAfterText returns the first retry time announced in out ("" when
// none).
func retryAfterText(out string) string {
	m := retryAfterRe.FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m[1])
}

// limitResetRe captures the time after "resets" in a limit message ("resets
// 3:45pm", "resets Mon 12:00am", "resets on November 1 at 00:00 UTC", "Resets
// in 3h20m5s."), up to the end of the sentence, a parenthesis or a middle dot.
// The time starts with a digit or the name of a day or month.
var limitResetRe = regexp.MustCompile(`(?m)\b[Rr]esets\s+(?:(?:at|on|in)\s+)?([A-Z0-9][^\n()\x{00B7}\x{2219}]*?)\s*(?:\.\s|\.?$|[()\x{00B7}\x{2219}])`)

// limitRetryText returns the retry time named in one limit message: what
// follows "resets", else what retryAfterText finds.
func limitRetryText(msg string) string {
	if m := limitResetRe.FindStringSubmatch(msg); m != nil {
		return m[1]
	}
	return retryAfterText(msg)
}

// detectRateLimit runs the detector of the provider when it has one, else the
// generic markers.
func detectRateLimit(p Provider, out string) RateLimitOutcome {
	if d, ok := p.(RateLimitDetector); ok {
		return d.DetectRateLimit(out)
	}
	return DetectRateLimitMarkers(out)
}

// usageLimitRetryRe captures the retry text of a usage-limit error message
// ("usage limit reached (retry after 7:22 PM)").
var usageLimitRetryRe = regexp.MustCompile(`^` + usageLimitPrefix + ` \(retry after (.+)\)$`)

// UsageLimitRetryAfter returns the retry text of a usage-limit error message
// ("7:22 PM"; "" when the message names none).
func UsageLimitRetryAfter(msg string) string {
	if m := usageLimitRetryRe.FindStringSubmatch(strings.TrimSpace(msg)); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// retryClockLayouts are the forms of a retry time of day.
var retryClockLayouts = []string{"3:04 PM", "3:04PM", "3 PM", "3PM", "15:04"}

var (
	retryWeekdayRe = regexp.MustCompile(`(?i)^(sun|mon|tue|wed|thu|fri|sat)[a-z]* (.+)$`)
	// retryDateRe splits a date into month and day (or an ISO date), year and
	// time of day; the last two may be missing.
	retryDateRe     = regexp.MustCompile(`(?i)^(?:((?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]* \d{1,2})(?: (\d{4}))?|(\d{4}-\d{2}-\d{2}))(?: at)?(?: (.+))?$`)
	retryOrdinalRe  = regexp.MustCompile(`(\d)(st|nd|rd|th)\b`)
	retryDurationRe = regexp.MustCompile(`(?i)(\d+)\s*(days?|d|hours?|hrs?|h|minutes?|mins?|m|seconds?|secs?|s)\b`)
)

// parseRetryClock reads a time of day ("7:22 PM", "3pm", "19:22").
func parseRetryClock(text string) (hour, minute int, ok bool) {
	for _, layout := range retryClockLayouts {
		if t, err := time.Parse(layout, strings.ToUpper(text)); err == nil {
			return t.Hour(), t.Minute(), true
		}
	}
	return 0, 0, false
}

// parseRetryDate reads a date with or without a year and a time of day. A
// date alone is its start in UTC, which is when a budget starts anew. Without
// a year it is the date nearest after now, or up to a day before.
func parseRetryDate(m []string, now time.Time) (time.Time, bool) {
	var day time.Time
	var err error
	if m[3] != "" {
		day, err = time.Parse("2006-01-02", m[3])
	} else if day, err = time.Parse("Jan 2", m[1]); err != nil {
		day, err = time.Parse("January 2", m[1])
	}
	if err != nil {
		return time.Time{}, false
	}
	loc, hour, minute := time.UTC, 0, 0
	if m[4] != "" {
		var ok bool
		if hour, minute, ok = parseRetryClock(m[4]); !ok {
			return time.Time{}, false
		}
		loc = now.Location()
	}
	year := day.Year()
	if m[3] == "" {
		year = now.Year()
		if m[2] != "" {
			year, _ = strconv.Atoi(m[2])
		}
	}
	at := time.Date(year, day.Month(), day.Day(), hour, minute, 0, 0, loc)
	if m[3] == "" && m[2] == "" && at.Before(now.AddDate(0, 0, -1)) {
		at = at.AddDate(1, 0, 0)
	}
	return at, true
}

// ParseRetryTime converts the retry text of a usage limit into the time the
// limit is lifted, as seen at now (the CLI prints the machine's local time
// unless the text ends in "UTC"): a time of day ("7:22 PM", "19:22") is the
// next such time after now, a weekday with a time ("Mon 12:00am") the next
// such time on that weekday, a date ("Sep 30th, 2026 7:22 PM", "November 1 at
// 00:00 UTC", "Dec 1") is read by parseRetryDate, and a duration ("3 hours",
// "1 hour 30 minutes", "3h20m5s") is added to now. ok is false for anything
// else.
func ParseRetryTime(text string, now time.Time) (time.Time, bool) {
	text = strings.TrimSuffix(strings.TrimSpace(text), ".")
	if t, err := time.Parse(time.RFC3339, text); err == nil {
		return t, true
	}
	norm := strings.Join(strings.Fields(retryOrdinalRe.ReplaceAllString(strings.ReplaceAll(text, ",", " "), "$1")), " ")
	if norm == "" {
		return time.Time{}, false
	}
	if local, ok := strings.CutSuffix(norm, " UTC"); ok {
		return ParseRetryTime(local, now.UTC())
	}
	if d, err := time.ParseDuration(norm); err == nil && d >= 0 {
		return now.Add(d), true
	}
	if m := retryWeekdayRe.FindStringSubmatch(norm); m != nil {
		at, ok := ParseRetryTime(m[2], now)
		if !ok || at.Sub(now) > 24*time.Hour {
			return time.Time{}, false // no time of day
		}
		for !strings.EqualFold(at.Weekday().String()[:3], m[1]) {
			at = at.AddDate(0, 0, 1)
		}
		return at, true
	}
	if hour, minute, ok := parseRetryClock(norm); ok {
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
		if !at.After(now) {
			at = at.AddDate(0, 0, 1)
		}
		return at, true
	}
	if m := retryDateRe.FindStringSubmatch(norm); m != nil {
		return parseRetryDate(m, now)
	}
	matches := retryDurationRe.FindAllStringSubmatch(norm, -1)
	if len(matches) == 0 || strings.TrimSpace(retryDurationRe.ReplaceAllString(norm, "")) != "" {
		return time.Time{}, false
	}
	var d time.Duration
	for _, m := range matches {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return time.Time{}, false
		}
		switch unit := strings.ToLower(m[2]); {
		case strings.HasPrefix(unit, "d"):
			d += time.Duration(n) * 24 * time.Hour
		case strings.HasPrefix(unit, "h"):
			d += time.Duration(n) * time.Hour
		case strings.HasPrefix(unit, "m"):
			d += time.Duration(n) * time.Minute
		default:
			d += time.Duration(n) * time.Second
		}
	}
	return now.Add(d), true
}
