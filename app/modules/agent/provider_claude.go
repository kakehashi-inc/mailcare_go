package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// claude (Anthropic Claude Code CLI). Everything specific to this provider
// lives in this file; the shared pipeline (run.go / executor.go) never
// mentions it.

func init() {
	registerProvider(claudeProvider{})
}

type claudeProvider struct{}

func (claudeProvider) Name() string  { return "claude" }
func (claudeProvider) Label() string { return "Claude Code" }

// claudeRunSettings overrides the settings of the user for one run: no hooks,
// and the file tools confined to the workspace.
const claudeRunSettings = `{"disableAllHooks":true,"permissions":{"blockReadsOutsideWorkingDirectories":true,"blockWritesOutsideWorkingDirectories":true}}`

// Command: claude -p runs non-interactively and takes the prompt on stdin.
// Read is the only built-in tool that exists (--tools) and no MCP server is
// loaded (--strict-mcp-config without a configuration), so the agent has
// neither a shell nor network tools. dontAsk refuses every call that would
// need an approval, whatever permission mode the settings of the user choose;
// reading inside the workspace needs none. No session is saved, so no copy of
// the evidence stays in the profile of claude.
func (claudeProvider) Command() []string {
	return []string{"claude", "-p",
		"--tools", "Read",
		"--permission-mode", "dontAsk",
		"--strict-mcp-config",
		"--settings", claudeRunSettings,
		"--no-session-persistence",
	}
}

// claudeAliases are the model aliases of claude; each one stands for the
// latest model of its family.
var claudeAliases = []string{"fable", "opus", "sonnet", "haiku"}

// claudeEfforts are the effort levels the models behind claudeAliases accept.
var claudeEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// claudeListInput asks claude what it offers. It is a control message of the
// stream-json protocol, not a prompt: no model is called.
const claudeListInput = `{"type":"control_request","request_id":"1","request":{"subtype":"initialize"}}` + "\n"

// ListModels (ModelLister): the answer to claudeListInput names every model of
// the signed-in account with its effort levels. Its entry "default" is what
// claude uses when no model is named.
func (claudeProvider) ListModels(ctx context.Context) (Catalog, error) {
	out, err := askCLI(ctx, []string{"claude", "-p",
		"--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--strict-mcp-config",
		"--settings", claudeRunSettings,
		"--no-session-persistence",
	}, claudeListInput)
	if err != nil {
		return Catalog{}, err
	}
	return parseClaudeModels(out)
}

// parseClaudeModels reads the answer among the messages claude prints, one
// JSON object per line.
func parseClaudeModels(out []byte) (Catalog, error) {
	for _, line := range strings.Split(string(out), "\n") {
		var msg struct {
			Type     string `json:"type"`
			Response struct {
				Error    string `json:"error"`
				Response struct {
					Models []struct {
						Value  string   `json:"value"`
						Levels []string `json:"supportedEffortLevels"`
					} `json:"models"`
				} `json:"response"`
			} `json:"response"`
		}
		if json.Unmarshal([]byte(line), &msg) != nil || msg.Type != "control_response" {
			continue
		}
		if msg.Response.Error != "" {
			return Catalog{}, errors.New(msg.Response.Error)
		}
		var c Catalog
		for _, m := range msg.Response.Response.Models {
			levels := append([]string{}, m.Levels...)
			if m.Value == "default" {
				c.DefaultLevels = levels
				continue
			}
			c.Models = append(c.Models, CatalogModel{Name: m.Value, Levels: levels})
		}
		return c, nil
	}
	return Catalog{}, errors.New("the CLI gave no answer")
}

// ModelOption / ModelArgs / Models (ModelSelector): --model takes an alias or
// the full name of a model. claude keeps no list of the models on disk, so
// Models names the aliases.
func (claudeProvider) ModelOption() string { return "--model" }

func (claudeProvider) ModelArgs(model string) []string { return []string{"--model", model} }

func (claudeProvider) Models() []string { return append([]string(nil), claudeAliases...) }

// ReasoningOption / ReasoningArgs / ReasoningLevels (ReasoningSelector):
// --effort <level>. A model that does not know the level runs at the highest
// one it accepts below it.
func (claudeProvider) ReasoningOption() string { return "--effort" }

func (claudeProvider) ReasoningArgs(level string) []string { return []string{"--effort", level} }

func (claudeProvider) ReasoningLevels() map[string][]string {
	out := make(map[string][]string, len(claudeAliases))
	for _, alias := range claudeAliases {
		out[alias] = append([]string(nil), claudeEfforts...)
	}
	return out
}

// claudeLimitMarkers are lower-case messages of claude about a used-up
// allowance, credit or budget, and a model under high load
// (https://code.claude.com/docs/en/errors).
var claudeLimitMarkers = []string{
	"you've hit your",
	"usage limit",
	"spend limit reached",
	"fable limit reached",
	"usage credit",
	"out of extra usage",
	"credit balance is too low",
	"credit balance too low",
	"exceeds your group's budget",
	"usage is paused for your organization",
	"is experiencing high load",
}

// claudeAPIErrorMarker is on the lines in which claude reports an answer of
// the API that it could not work with; claudeOverloadMarkers name a server out
// of capacity on such a line.
const claudeAPIErrorMarker = "api error"

var claudeOverloadMarkers = []string{"overloaded", "at capacity"}

// DetectRateLimit (RateLimitDetector): a refusal is a line with one of
// claudeLimitMarkers ("You've hit your session limit", then a middle dot and
// "resets 3:45pm"), or an "API Error" line that speaks of a rate limit or an
// overload. The generic markers count only there, because an answer without a
// report may quote the mail.
func (claudeProvider) DetectRateLimit(out string) RateLimitOutcome {
	return detectLimitLines(out, func(line string) (string, bool) {
		return line, containsAny(line, claudeLimitMarkers) ||
			containsAny(line, []string{claudeAPIErrorMarker}) &&
				(hasRateLimitMarker(line) || containsAny(line, claudeOverloadMarkers))
	})
}
