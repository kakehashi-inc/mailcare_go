package agent

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestClaudeCommand(t *testing.T) {
	p, ok := lookupProvider("claude")
	if !ok {
		t.Fatal("claude must be registered")
	}
	base := p.Command()
	if base[0] != "claude" || usesPromptFile(base) || slices.Contains(base, "{prompt}") {
		t.Errorf("claude takes the prompt on stdin: %v", base)
	}
	if i := slices.Index(base, "--tools"); i < 0 || base[i+1] != "Read" {
		t.Errorf("only the Read tool may exist: %v", base)
	}
	var settings struct {
		DisableAllHooks bool `json:"disableAllHooks"`
		Permissions     struct {
			Reads  bool `json:"blockReadsOutsideWorkingDirectories"`
			Writes bool `json:"blockWritesOutsideWorkingDirectories"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(claudeRunSettings), &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.DisableAllHooks || !settings.Permissions.Reads || !settings.Permissions.Writes {
		t.Errorf("settings = %+v", settings)
	}
	want := append(slices.Clone(base), "--model", "opus", "--effort", "high")
	if got := providerCommand(p, "opus", "high"); !slices.Equal(got, want) {
		t.Errorf("with model and effort: %v, want %v", got, want)
	}
}

func TestClaudeReasoning(t *testing.T) {
	for _, c := range []struct {
		model, level string
		ok           bool
	}{
		{"", "max", true},
		{"opus", "xhigh", true},
		{"opus", "extreme", false},
		{"", "extreme", false},
		{"claude-opus-5-5", "high", true}, // a full name is not listed: only the shape is checked
	} {
		if err := CheckReasoningEffort("claude", c.model, c.level); (err == nil) != c.ok {
			t.Errorf("CheckReasoningEffort(%q, %q) = %v, want ok=%v", c.model, c.level, err, c.ok)
		}
	}
}

func TestClaudeModels(t *testing.T) {
	c, err := parseClaudeModels([]byte(`{"type":"system"}
{"type":"control_response","response":{"subtype":"success","response":{"models":[
`))
	if err == nil {
		t.Errorf("a cut answer must fail: %+v", c)
	}
	c, err = parseClaudeModels([]byte(`{"type":"system"}
{"type":"control_response","response":{"subtype":"success","response":{"models":[{"value":"default","supportedEffortLevels":["low","high"]},{"value":"opus","supportedEffortLevels":["low","high","max"]},{"value":"claude-haiku-4-5"}]}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	levels := c.levels()
	if !slices.Equal(c.names(), []string{"opus", "claude-haiku-4-5"}) || !slices.Equal(levels[""], []string{"low", "high"}) ||
		!slices.Equal(levels["opus"], []string{"low", "high", "max"}) {
		t.Errorf("catalog = %+v", c)
	}
	if got, ok := levels["claude-haiku-4-5"]; !ok || len(got) != 0 {
		t.Errorf("a model without levels accepts none: %v %v", got, ok)
	}
	if _, err := parseClaudeModels([]byte(`{"type":"control_response","response":{"subtype":"error","error":"refused"}}`)); err == nil {
		t.Error("a refusal must be an error")
	}
}

func TestClaudeDetectRateLimit(t *testing.T) {
	for _, c := range []struct {
		name, out string
		limited   bool
		retry     string
	}{
		{"session limit", "You've hit your session limit \u00b7 resets 3:45pm\n", true, "3:45pm"},
		{"weekly limit", "You've hit your weekly limit \u00b7 resets Mon 12:00am\n", true, "Mon 12:00am"},
		{"time zone", "You've hit your session limit \u00b7 resets 3pm (Asia/Tokyo)\n", true, "3pm"},
		{"model limit", "You've hit your Opus limit \u00b7 resets 3:45pm\n", true, "3:45pm"},
		{"shared budget", "You've hit your team's shared budget \u00b7 ask your admin to raise it at https://claude.ai/admin-settings/usage \u00b7 your session limit resets 3:45pm\n", true, "3:45pm"},
		{"spend cap", "spend limit reached \u00b7 resets Dec 1\n", true, "Dec 1"},
		{"spend cap with its period", "spend limit reached (daily; resets 2026-08-09 00:00 UTC)\n", true, "2026-08-09 00:00 UTC"},
		{"group budget", "This request exceeds your group's budget. Ask your organization's admins to raise it, or try again after it resets on November 1 at 00:00 UTC.\n", true, "November 1 at 00:00 UTC"},
		{"credits", "Credit balance is too low\n", true, ""},
		{"credits, short", "Credit balance too low \u00b7 Add funds: https://platform.claude.com/settings/billing\n", true, ""},
		{"usage credits", "You're out of usage credits\n", true, ""},
		{"usage credits required", "API Error: Usage credits required for 1M context \u00b7 run /usage-credits to turn them on\n", true, ""},
		{"usage credits for the model", "Claude stopped here because Fable 5.1 now requires usage credits.\n", true, ""},
		{"overloaded", "API Error: Repeated 529 Overloaded errors. The API is at capacity \u2014 this is usually temporary. Try again in a moment. If it persists, check https://status.claude.com.\n", true, "a moment"},
		{"high load", "Opus is experiencing high load, please use /model to switch to Sonnet\n", true, ""},
		{"other API error", "API Error: 400 messages: text content blocks must be non-empty\n", false, ""},
		{"mail quoted in the answer", "The server answered: 421 4.7.28 rate limit exceeded, too many requests, try again at 7:22 PM.\n", false, ""},
		{"throttled", "API Error: Server is temporarily limiting requests (not your usage limit)\n", true, ""},
		{"rejected", "API Error: Request rejected (429) \u00b7 this may be a temporary capacity issue.\n", true, ""},
		{"not signed in", "Not logged in \u00b7 Please run /login\n", false, ""},
	} {
		if got := detectRateLimit(claudeProvider{}, c.out); got.Limited != c.limited || got.RetryAfter != c.retry {
			t.Errorf("%s: got %+v, want limited=%v retry=%q", c.name, got, c.limited, c.retry)
		}
	}
}
