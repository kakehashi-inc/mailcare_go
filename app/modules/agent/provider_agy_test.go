package agent

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestAgyCommand(t *testing.T) {
	p, ok := lookupProvider("agy")
	if !ok {
		t.Fatal("agy must be registered")
	}
	base := p.Command()
	if base[0] != "agy" || !usesPromptFile(base) || slices.Contains(base, "{prompt}") {
		t.Errorf("agy reads the prompt from its file: %v", base)
	}
	var settings struct {
		AgentMode   *string `json:"agentMode"`
		Permissions struct {
			Allow []string `json:"allow"`
			Deny  []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(agyRunSettings), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.AgentMode == nil || *settings.AgentMode != "" {
		t.Error("the mode that approves nothing by itself must be selected")
	}
	if !slices.Equal(settings.Permissions.Allow, []string{"read_file(PROMPT.md)", "read_file(evidence)"}) {
		t.Errorf("allow = %v", settings.Permissions.Allow)
	}
	for _, rule := range []string{"write_file(*)", "command(*)", "mcp(*)", "read_url(*)", "execute_url(*)"} {
		if !slices.Contains(settings.Permissions.Deny, rule) {
			t.Errorf("%s is not denied", rule)
		}
	}
	want := append(slices.Clone(base), "--model", "gemini-4-neon", "--effort", "low")
	if got := providerCommand(p, "gemini-4-neon", "low"); !slices.Equal(got, want) {
		t.Errorf("with model and effort: %v, want %v", got, want)
	}
}

func TestAgyReasoning(t *testing.T) {
	for _, c := range []struct {
		model, level string
		ok           bool
	}{
		{"", "high", true},
		{"", "max", false},
		{"gemini-4-neon", "xhigh", true}, // a named model is not listed: only the shape is checked
	} {
		if err := CheckReasoningEffort("agy", c.model, c.level); (err == nil) != c.ok {
			t.Errorf("CheckReasoningEffort(%q, %q) = %v, want ok=%v", c.model, c.level, err, c.ok)
		}
	}
}

func TestAgyModels(t *testing.T) {
	c := parseAgyModels("Fetching available models...\n" +
		"gemini-4-neon-high\tGemini Neon (High)\ngemini-4-neon-xhigh\tGemini Neon (XHigh)\ngemini-4-neon-low\tGemini Neon (Low)\n" +
		"gemini-pro-orchestrator\tOrchestrator\r\nsolo-medium\tSolo (Medium)\n" +
		"claude-opus-5-5-low\tOpus (Low)\nclaude-opus-5-5-medium\tOpus (Medium)\nclaude-opus-5-5-high\tOpus (High)\n")
	if want := []string{"gemini-4-neon", "gemini-pro-orchestrator", "solo-medium", "claude-opus-5-5"}; !slices.Equal(c.names(), want) {
		t.Errorf("models = %v, want %v", c.names(), want)
	}
	levels := c.levels()
	for model, want := range map[string][]string{
		"gemini-4-neon":           {"low", "high", "xhigh"},
		"gemini-4-neon-xhigh":     {"xhigh"}, // the full name accepts only its own level
		"gemini-pro-orchestrator": {},
		"solo-medium":             {"medium"},
		"claude-opus-5-5":         {"low", "medium", "high"},
	} {
		if got, ok := levels[model]; !ok || !slices.Equal(got, want) {
			t.Errorf("levels of %s = %v, want %v", model, got, want)
		}
	}
}

func TestAgyDetectRateLimit(t *testing.T) {
	for _, c := range []struct {
		name, out string
		limited   bool
		retry     string
	}{
		{"quota", `AGY_ERROR: {"short_error":"RESOURCE_EXHAUSTED (code 429): Individual quota reached. Resets in 3h20m5s.","status":"RESOURCE_EXHAUSTED","error_code":429,"retryable":true}` + "\n", true, "3h20m5s"},
		{"quota without a time", `AGY_ERROR: {"short_error":"Too busy","status":"","error_code":429}` + "\r\n", true, ""},
		{"other API error", `AGY_ERROR: {"short_error":"INVALID_ARGUMENT (code 400): token 429","status":"INVALID_ARGUMENT","error_code":400}` + "\n", false, ""},
		{"not JSON", "AGY_ERROR: HTTP 429\n", true, ""},
		{"text only: quota", `AGY_ERROR: {"short_error":"You have exhausted your quota on this model."}`, true, ""},
		{"text only: reset time", `AGY_ERROR: {"short_error":"You've reached your weekly quota limit. Resets in 3h20m5s."}`, true, "3h20m5s"},
		{"text only: busy", `AGY_ERROR: {"short_error":"Our servers are experiencing high traffic right now, please try again in a minute."}`, true, "a minute"},
		{"text only: other error", `AGY_ERROR: {"short_error":"print timeout after 5m0s: 1 task terminated"}`, false, ""},
		{"no capacity", `AGY_ERROR: {"short_error":"UNAVAILABLE (code 503): MODEL_CAPACITY_EXHAUSTED","status":"UNAVAILABLE","error_code":503}`, true, ""},
		{"no connection", `AGY_ERROR: {"short_error":"UNAVAILABLE (code 503): connection refused","status":"UNAVAILABLE","error_code":503}`, false, ""},
		{"prepaid balance", `AGY_ERROR: {"short_error":"Your organization's prepaid balance is insufficient. Contact your administrator to add funds.","status":"FAILED_PRECONDITION","error_code":400}`, true, ""},
		{"quota message alone", "Error: individual quota reached\n", true, ""},
		{"mail quoted in the answer", "The server answered: 452 4.2.2 quota exceeded, too many requests, try again at 7:22 PM.\n", false, ""},
		{"permission refused", "jetski: no output produced - a tool required the \"read_file\" permission\n", false, ""},
	} {
		if got := detectRateLimit(agyProvider{}, c.out); got.Limited != c.limited || got.RetryAfter != c.retry {
			t.Errorf("%s: got %+v, want limited=%v retry=%q", c.name, got, c.limited, c.retry)
		}
	}
}
