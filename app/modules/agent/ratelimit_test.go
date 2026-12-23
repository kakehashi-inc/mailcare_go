package agent

import (
	"testing"
	"time"
)

const codexUsageLimit = "ERROR: You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/codex/settings/usage to purchase more credits or try again at 7:22 PM.\n"

func TestDetectRateLimitMarkers(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		limited bool
		retry   string
	}{
		{"codex usage limit", "OpenAI Codex v0\nsession id: 1234\n" + codexUsageLimit + codexUsageLimit, true, "7:22 PM"},
		{"rate limit with reset", "error: rate limit exceeded, resets in 3 hours 12 minutes.\n", true, "3 hours 12 minutes"},
		{"http 429", "request failed: HTTP 429 Too Many Requests\n", true, ""},
		{"429 on an error line", "Error: status 429\n", true, ""},
		{"429 elsewhere", "session id: 0429-abcd\nturn 429 finished\n", false, ""},
		{"quota", "insufficient_quota: quota exceeded for this month\n", true, ""},
		{"clean", "codex\n" + sampleReport + "\n", false, ""},
		{"empty", "", false, ""},
	}
	for _, c := range cases {
		got := DetectRateLimitMarkers(c.out)
		if got.Limited != c.limited || got.RetryAfter != c.retry {
			t.Errorf("%s: got %+v want limited=%v retry=%q", c.name, got, c.limited, c.retry)
		}
	}
	if msg := (RateLimitOutcome{Limited: true, RetryAfter: "7:22 PM"}).ErrorMessage(); msg != "usage limit reached (retry after 7:22 PM)" {
		t.Errorf("error message: %q", msg)
	}
	if msg := (RateLimitOutcome{Limited: true}).ErrorMessage(); msg != "usage limit reached" {
		t.Errorf("error message without time: %q", msg)
	}
	if msg := (RateLimitOutcome{}).ErrorMessage(); msg != "" {
		t.Errorf("not limited must render empty, got %q", msg)
	}
}

// hookProvider implements RateLimitDetector with a canned answer.
type hookProvider struct {
	fakeProvider
	outcome RateLimitOutcome
	seen    string
}

func (h *hookProvider) DetectRateLimit(out string) RateLimitOutcome {
	h.seen = out
	return h.outcome
}

func TestDetectRateLimitUsesProviderHook(t *testing.T) {
	var _ RateLimitDetector = codexProvider{}
	if got := detectRateLimit(codexProvider{}, codexUsageLimit); !got.Limited || got.RetryAfter != "7:22 PM" {
		t.Fatalf("codex hook: %+v", got)
	}
	h := &hookProvider{fakeProvider: fakeProvider{name: "hook"}, outcome: RateLimitOutcome{Limited: true, RetryAfter: "tomorrow"}}
	if got := detectRateLimit(h, "anything"); got != h.outcome || h.seen != "anything" {
		t.Fatalf("provider hook not used: %+v seen=%q", got, h.seen)
	}
	if got := detectRateLimit(fakeProvider{name: "plain"}, codexUsageLimit); !got.Limited {
		t.Fatal("providers without a hook fall back to the generic markers")
	}
}

func TestCodexDetectRateLimit(t *testing.T) {
	for _, c := range []struct {
		name, out string
		limited   bool
		retry     string
	}{
		{"usage limit", "ERROR: You\u2019ve hit your usage limit. Upgrade to Pro, or try again at Dec 26th, 2026 7:22 PM.\n", true, "Dec 26th, 2026 7:22 PM"},
		{"no time", "ERROR: You\u2019ve hit your usage limit. Try again later.\n", true, ""},
		{"plan", "ERROR: To use Codex with your ChatGPT plan, upgrade to Plus: https://chatgpt.com/explore/plus.\n", true, ""},
		{"quota", "ERROR: Quota exceeded. Check your plan and billing details.\n", true, ""},
		{"429", "ERROR: exceeded retry limit, last status: 429 Too Many Requests, request id: 1\n", true, ""},
		{"workspace credits", "ERROR: Your workspace is out of credits. Add credits to continue.\n", true, ""},
		{"spend cap", "ERROR: You hit your spend cap set in your workspace. Increase your spend cap to continue.\n", true, ""},
		{"spend limit", "ERROR: Your API project has reached its spend limit.\n", true, ""},
		{"capacity", "ERROR: Selected model is at capacity. Please try a different model.\n", true, ""},
		{"restricted capacity", "ERROR: Policy-restricted capacity is unavailable. Please try again later.\n", true, ""},
		{"flex capacity", "ERROR: Flex capacity unavailable.\n", true, ""},
		{"high demand", "ERROR: We\u2019re currently experiencing high demand, which may cause temporary errors.\n", true, ""},
		{"other error", "ERROR: stream disconnected before completion\n", false, ""},
		{"mail in the output of a command", "exec\ncat evidence/1.eml\n421 4.7.28 rate limit exceeded, too many requests, try again at 7:22 PM.\n552 quota exceeded\nERROR: stream disconnected before completion\n", false, ""},
	} {
		if got := detectRateLimit(codexProvider{}, c.out); got.Limited != c.limited || got.RetryAfter != c.retry {
			t.Errorf("%s: got %+v, want limited=%v retry=%q", c.name, got, c.limited, c.retry)
		}
	}
}

func TestIsUsageLimitMessage(t *testing.T) {
	for _, o := range []RateLimitOutcome{{Limited: true}, {Limited: true, RetryAfter: "7:22 PM"}} {
		if !IsUsageLimitMessage(o.ErrorMessage()) {
			t.Errorf("%q not recognized", o.ErrorMessage())
		}
	}
	if IsUsageLimitMessage("Codex produced no report") || IsUsageLimitMessage("") {
		t.Error("other failures are not usage limits")
	}
}

func TestParseRetryTime(t *testing.T) {
	loc := time.FixedZone("JST", 9*3600)
	now := time.Date(2026, 9, 28, 12, 0, 0, 0, loc)
	cases := []struct {
		text string
		want time.Time
		ok   bool
	}{
		{"3:35 PM", time.Date(2026, 9, 28, 15, 35, 0, 0, loc), true},
		{"3:35 PM.", time.Date(2026, 9, 28, 15, 35, 0, 0, loc), true},
		{"7:22 am", time.Date(2026, 9, 29, 7, 22, 0, 0, loc), true}, // already past today: tomorrow
		{"19:22", time.Date(2026, 9, 28, 19, 22, 0, 0, loc), true},
		{"11 PM", time.Date(2026, 9, 28, 23, 0, 0, 0, loc), true},
		{"Sep 30th, 2026 7:22 PM", time.Date(2026, 9, 30, 19, 22, 0, 0, loc), true},
		{"Oct 1 8:05 AM", time.Date(2026, 10, 1, 8, 5, 0, 0, loc), true},
		{"Dec 26, 3pm", time.Date(2026, 12, 26, 15, 0, 0, 0, loc), true},
		{"Jan 2 at 3:45pm", time.Date(2027, 1, 2, 15, 45, 0, 0, loc), true},
		{"Dec 1", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), true},
		{"November 1 at 00:00 UTC", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), true},
		{"2026-10-09 00:00 UTC", time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), true},
		{"2026-10-09 08:30", time.Date(2026, 10, 9, 8, 30, 0, 0, loc), true},
		{"2026-10-09T08:30:00+09:00", time.Date(2026, 10, 9, 8, 30, 0, 0, loc), true},
		{"5am UTC", time.Date(2026, 9, 28, 5, 0, 0, 0, time.UTC), true},
		{"Dec 41", time.Time{}, false},
		{"Dec 1 or later", time.Time{}, false},
		{"3 hours", now.Add(3 * time.Hour), true},
		{"1 hour 30 minutes", now.Add(90 * time.Minute), true},
		{"15 minutes", now.Add(15 * time.Minute), true},
		{"3h20m5s", now.Add(3*time.Hour + 20*time.Minute + 5*time.Second), true},
		{"3:45pm", time.Date(2026, 9, 28, 15, 45, 0, 0, loc), true},
		// now is a Monday, 12:00.
		{"Mon 12:00am", time.Date(2026, 10, 5, 0, 0, 0, 0, loc), true},
		{"Mon 3:45pm", time.Date(2026, 9, 28, 15, 45, 0, 0, loc), true},
		{"Thursday 9am", time.Date(2026, 10, 1, 9, 0, 0, 0, loc), true},
		{"Mon", time.Time{}, false},
		{"Mon Sep 30, 2026 7:22 PM", time.Time{}, false},
		{"", time.Time{}, false},
		{"later", time.Time{}, false},
		{"3 hours or so", time.Time{}, false},
	}
	for _, c := range cases {
		got, ok := ParseRetryTime(c.text, now)
		if ok != c.ok || (ok && !got.Equal(c.want)) {
			t.Errorf("ParseRetryTime(%q) = %v, %v; want %v, %v", c.text, got, ok, c.want, c.ok)
		}
	}
	if got := UsageLimitRetryAfter("usage limit reached (retry after 3:35 PM)"); got != "3:35 PM" {
		t.Errorf("UsageLimitRetryAfter = %q", got)
	}
	if got := UsageLimitRetryAfter("usage limit reached"); got != "" {
		t.Errorf("UsageLimitRetryAfter without time = %q", got)
	}
}

func TestFailureSettles(t *testing.T) {
	for msg, want := range map[string]bool{
		"usage limit reached (retry after 3:35 PM)":        false,
		"usage limit reached":                              false,
		"analysis canceled: context canceled":              false,
		CanceledMessage("interrupted by a server restart"): false,
		"Codex produced no report":                         true,
		"Codex could not run: exec: not found":             true,
	} {
		if got := FailureSettles(msg); got != want {
			t.Errorf("FailureSettles(%q) = %v, want %v", msg, got, want)
		}
	}
}
