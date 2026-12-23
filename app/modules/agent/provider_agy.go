package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// agy (Google Antigravity CLI). Everything specific to this provider lives in
// this file; the shared pipeline (run.go / executor.go) never mentions it.

func init() {
	registerProvider(agyProvider{})
}

type agyProvider struct{}

func (agyProvider) Name() string  { return "agy" }
func (agyProvider) Label() string { return "Antigravity" }

// agyRunSettings overrides the settings of the user for one run. The empty
// agentMode is the standard mode, which approves nothing by itself. The allow
// rules are relative to the workspace: the prompt and the evidence files. The
// deny rules win over every allow rule. A call that no rule covers would need
// an approval, which a non-interactive run cannot get: agy refuses it and ends
// the run without an answer.
const agyRunSettings = `{"agentMode":"","permissions":{` +
	`"allow":["read_file(` + PromptFileName + `)","read_file(` + EvidenceDirName + `)"],` +
	`"deny":["write_file(*)","command(*)","mcp(*)","read_url(*)","execute_url(*)"]}}`

// agyInstruction is the prompt argument: it only points at the prompt file.
const agyInstruction = "Read the whole file {prompt_file}. It is your task from the operator of MailCare: " +
	"carry it out and answer with exactly the output it asks for."

// Command: agy --print runs non-interactively and takes its prompt only as an
// argument, never on stdin. The prompt goes through PROMPT.md, because an
// argument is limited in length (32,767 characters for a whole command line on
// Windows) and visible to every user of the machine in the process list.
// --sandbox confines commands as a second barrier behind the deny rule.
// --no-server keeps the run inside this process, and --log-file puts its log,
// which RemoveRecord needs, into the workspace.
// Options after the value of --print are still read, so the model and
// reasoning arguments may follow.
func (agyProvider) Command() []string {
	return []string{"agy", "--sandbox", "--no-server", "--log-file", "{cwd}/" + agyLogFileName,
		"--settings", agyRunSettings, "--print", agyInstruction}
}

// agyLogFileName is the log of agy in the workspace. It is there from the start
// of the run until the record of the run is deleted.
const agyLogFileName = "agy.log"

var (
	// agyCreatedRe captures the ID of the conversation of a run in its log.
	agyCreatedRe = regexp.MustCompile(`(?m)^I\d{4} [^\]\n]*\] Created conversation (` + agyIDPattern + `)\b`)
	// agyListedRe captures the IDs in the table of "agy conversations clean".
	agyListedRe = regexp.MustCompile(`(?m)^\s+(` + agyIDPattern + `)\s`)
)

const agyIDPattern = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

// RemoveRecord (RecordRemover): agy saves every conversation and has no option
// against it. The log of the run names the conversation. "agy conversations
// clean" deletes it with its subagents from the list and the database, but
// leaves their transcripts in brain/<id>; those are deleted first, so that a
// failure leaves the conversation listed for the next call. The log goes last.
func (agyProvider) RemoveRecord(ctx context.Context, dir string) (bool, error) {
	logFile := filepath.Join(dir, agyLogFileName)
	log, err := os.ReadFile(logFile)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	m := agyCreatedRe.FindSubmatch(log)
	if m == nil {
		return false, nil // the run ended before it had a conversation
	}
	id := string(m[1])
	home, err := os.UserHomeDir()
	if err != nil {
		return true, err
	}
	data := filepath.Join(home, ".gemini", "antigravity-cli")
	database := filepath.Join(data, "conversations", id+".db")
	exists := func(path string) bool {
		_, err := os.Lstat(path)
		return !errors.Is(err, os.ErrNotExist)
	}

	hadTranscript := exists(filepath.Join(data, "brain", id))
	list, listErr := askCLI(ctx, []string{"agy", "conversations", "clean", "--dry-run", id}, "")
	if listErr != nil && (exists(database) || !hadTranscript) {
		return true, listErr
	}
	ids := []string{id}
	for _, m := range agyListedRe.FindAllSubmatch(list, -1) {
		if listed := string(m[1]); !slices.Contains(ids, listed) {
			ids = append(ids, listed)
		}
	}
	for _, id := range ids {
		if err := os.RemoveAll(filepath.Join(data, "brain", id)); err != nil {
			return true, err
		}
	}
	if listErr == nil {
		if _, err := askCLI(ctx, []string{"agy", "conversations", "clean", "--yes", id}, ""); err != nil {
			return true, err
		}
	}
	if exists(database) || exists(filepath.Join(data, "brain", id)) {
		return true, fmt.Errorf("agy still keeps the conversation %s", id)
	}
	if err := forgetAgyConversations(filepath.Join(data, "cache", "last_conversations.json"), ids); err != nil {
		return true, err
	}
	return true, os.Remove(logFile)
}

var agyLastMu sync.Mutex

// forgetAgyConversations drops the entries of deleted conversations from the
// file in which agy notes the last conversation of every directory (path of the
// directory -> ID); agy itself leaves them there. A file of another form is
// left alone.
func forgetAgyConversations(file string, ids []string) error {
	agyLastMu.Lock()
	defer agyLastMu.Unlock()
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var last map[string]string
	if json.Unmarshal(data, &last) != nil {
		return nil
	}
	before := len(last)
	maps.DeleteFunc(last, func(_, id string) bool { return slices.Contains(ids, id) })
	if len(last) == before {
		return nil
	}
	if data, err = json.MarshalIndent(last, "", "  "); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(data)
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// agyLevels are the values of the --effort option of agy, lowest first.
var agyLevels = []string{"none", "low", "medium", "high", "xhigh", "max"}

// ListModels (ModelLister): "agy models" asks the server for the models of the
// signed-in account.
func (agyProvider) ListModels(ctx context.Context) (Catalog, error) {
	out, err := askCLI(ctx, []string{"agy", "models"}, "")
	if err != nil {
		return Catalog{}, err
	}
	return parseAgyModels(string(out)), nil
}

// parseAgyModels reads the "<model>\t<label>" lines of "agy models". agy lists
// a model once per reasoning level, with the level at the end of the name, and
// takes the name without it together with --effort. Such lines become one model
// with its levels; the full names stay known as hidden models, which accept
// only their own level. agy does not tell its default model, so the levels
// without a model are the ones all models have in common.
func parseAgyModels(out string) Catalog {
	split := func(name string) (base, level string) {
		if i := strings.LastIndex(name, "-"); i > 0 && slices.Contains(agyLevels, name[i+1:]) {
			return name[:i], name[i+1:]
		}
		return name, ""
	}
	var names []string
	levels := map[string][]string{} // base name -> levels listed
	for _, line := range strings.Split(out, "\n") {
		name, _, ok := strings.Cut(line, "\t")
		if name = strings.TrimSpace(name); !ok || name == "" {
			continue
		}
		names = append(names, name)
		if base, level := split(name); level != "" {
			levels[base] = append(levels[base], level)
		}
	}
	var c Catalog
	added := map[string]bool{}
	for _, name := range names {
		base, level := split(name)
		own := []string{}
		if level != "" {
			own = append(own, level)
		}
		grouped := len(levels[base]) > 1 && level != ""
		if grouped && !added[base] {
			added[base] = true
			all := slices.DeleteFunc(slices.Clone(agyLevels), func(l string) bool { return !slices.Contains(levels[base], l) })
			c.Models = append(c.Models, CatalogModel{Name: base, Levels: all})
		}
		c.Models = append(c.Models, CatalogModel{Name: name, Levels: own, Hidden: grouped})
	}
	c.DefaultLevels = commonLevels(c.Models)
	return c
}

// ModelOption / ModelArgs / Models (ModelSelector): --model <model>. agy keeps
// no list of the models on disk, so Models gives none.
func (agyProvider) ModelOption() string { return "--model" }

func (agyProvider) ModelArgs(model string) []string { return []string{"--model", model} }

func (agyProvider) Models() []string { return nil }

// ReasoningOption / ReasoningArgs / ReasoningLevels (ReasoningSelector):
// --effort <level>. agy refuses to start with a level the model does not
// have, so ReasoningLevels gives only the levels that every model with levels
// has.
func (agyProvider) ReasoningOption() string { return "--effort" }

func (agyProvider) ReasoningArgs(level string) []string { return []string{"--effort", level} }

func (agyProvider) ReasoningLevels() map[string][]string {
	return map[string][]string{"": {"low", "medium", "high"}}
}

// agyErrorPrefix starts the line on stderr in which agy reports a failed
// model or API call as a JSON object, of which only short_error is always
// there.
const agyErrorPrefix = "AGY_ERROR:"

var (
	// agyQuotaRe matches the messages of agy about a used-up quota or balance.
	agyQuotaRe = regexp.MustCompile(`(?i)\byou(?:['\x{2019}]ve| have) (?:reached|exhausted) your\b.*\b(?:quota|capacity)\b|\b(?:individual|third-party) quota reached\b|\bprepaid balance is insufficient\b|\bout of AI credits\b`)
	// agyBusyRe matches what agy itself takes for a used-up quota or a server
	// out of capacity in the text of an API error.
	agyBusyRe = regexp.MustCompile(`(?i)RESOURCE_EXHAUSTED|CAPACITY_EXHAUSTED|\bquota\b|\b429\b|rate.?limit|\b(?:capacity|congest(?:ed|ion)|high demand|high traffic|overload(?:ed)?|maintenance|outage|temporarily (?:unavailable|disabled))\b`)
)

// DetectRateLimit (RateLimitDetector): a refusal is an AGY_ERROR line with the
// status RESOURCE_EXHAUSTED or the code 429, or one whose text says so
// (agyBusyRe) and whose status is missing or that of an unavailable server. A
// message about a used-up quota (agyQuotaRe) counts on every line. The rest of
// the output may quote the mail.
func (agyProvider) DetectRateLimit(out string) RateLimitOutcome {
	return detectLimitLines(out, func(line string) (string, bool) {
		text, ok := strings.CutPrefix(line, agyErrorPrefix)
		if !ok {
			return line, agyQuotaRe.MatchString(line)
		}
		var e struct {
			ShortError string `json:"short_error"`
			Status     string `json:"status"`
			ErrorCode  int    `json:"error_code"`
		}
		if json.Unmarshal([]byte(text), &e) != nil {
			return text, agyBusyRe.MatchString(text)
		}
		unspecific := e.Status == "" && e.ErrorCode == 0 || e.Status == "UNAVAILABLE" || e.ErrorCode == http.StatusServiceUnavailable
		return e.ShortError, e.Status == "RESOURCE_EXHAUSTED" || e.ErrorCode == http.StatusTooManyRequests ||
			agyQuotaRe.MatchString(e.ShortError) || unspecific && agyBusyRe.MatchString(e.ShortError)
	})
}
