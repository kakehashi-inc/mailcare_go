package agent

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	agyRunID   = "11111111-1111-4111-8111-111111111111"
	agySubID   = "22222222-2222-4222-8222-222222222222"
	agyOtherID = "33333333-3333-4333-8333-333333333333"
)

// fakeAgy puts an agy on PATH that works on a home directory made for the test
// and returns its data directory, which already holds a conversation of the
// user. A run writes its log, its conversation and that of a subagent, then the
// answer (or waits, when it is to be stopped). "conversations clean" lists and
// deletes like agy: the transcripts stay.
func fakeAgy(t *testing.T, answer string, wait bool) (data string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	data = filepath.Join(home, ".gemini", "antigravity-cli")
	makeAgyConversation(t, data, agyOtherID)
	if err := os.WriteFile(filepath.Join(bin, "answer.txt"), []byte(answer), 0o600); err != nil {
		t.Fatal(err)
	}
	end := "cat '" + filepath.Join(bin, "answer.txt") + "'"
	if wait {
		end = "touch '" + filepath.Join(bin, "waiting") + "'; exec sleep 30"
	}
	script := `#!/bin/sh
data='` + data + `'
if [ "$1 $2" = "conversations clean" ]; then
	[ -e '` + filepath.Join(bin, "broken") + `' ] && { echo "database is locked" >&2; exit 1; }
	[ -e "$data/conversations/$4.db" ] || { echo "Error: conversation \"$4\" not found" >&2; exit 1; }
	echo "Matched 2 conversation(s) to delete (1.0 KB on disk):"
	echo "  ID                                    SIZE      MODIFIED    ROLE      TITLE"
	echo "  $4  0.5 KB  2026-12-23  main      About ` + agyOtherID + `"
	echo "  ` + agySubID + `  0.5 KB  2026-12-23  subagent  Part"
	[ "$3" = --yes ] && rm "$data/conversations/$4.db" "$data/conversations/` + agySubID + `.db"
	exit 0
fi
while [ $# -gt 0 ]; do [ "$1" = --log-file ] && log=$2; shift; done
for id in ` + agyRunID + ` ` + agySubID + `; do
	mkdir -p "$data/brain/$id" "$data/conversations"
	echo evidence > "$data/brain/$id/transcript.jsonl"
	echo evidence > "$data/conversations/$id.db"
done
mkdir -p "$data/cache"
printf '{"/home/user/project": "` + agyOtherID + `", "%s": "` + agyRunID + `"}' "$PWD" > "$data/cache/last_conversations.json"
echo "I1223 11:16:52.777614      25 server.go:1853] Language server listening" > "$log"
echo "I1223 11:16:55.613944       1 server.go:1629] Created conversation ` + agyRunID + ` (backend=X)" >> "$log"
` + end + "\n"
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return data
}

func makeAgyConversation(t *testing.T, data, id string) {
	t.Helper()
	for _, path := range []string{filepath.Join(data, "brain", id, "transcript.jsonl"), filepath.Join(data, "conversations", id+".db")} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("evidence\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// checkAgyRecords checks that the conversation of the user is untouched and
// whether those of the run are there.
func checkAgyRecords(t *testing.T, data string, want bool) {
	t.Helper()
	for id, want := range map[string]bool{agyOtherID: true, agyRunID: want, agySubID: want} {
		if got := exists(filepath.Join(data, "brain", id)); got != want {
			t.Errorf("transcript of %s: there = %v, want %v", id, got, want)
		}
		if got := exists(filepath.Join(data, "conversations", id+".db")); got != want {
			t.Errorf("database of %s: there = %v, want %v", id, got, want)
		}
	}
}

func TestAgyRecordRemovedAfterRun(t *testing.T) {
	data := fakeAgy(t, cannedSuccess, false)
	db, mailsRoot, agentRoot, address := newTestIndex(t)
	var lines []string
	rep, err := AnalyzeGroup(context.Background(), AnalyzeInput{
		MailsRoot: mailsRoot, AgentRoot: agentRoot, Address: address, Index: db, GroupKey: testGroupKey, Provider: "agy",
	}, func(s string) { lines = append(lines, s) })
	if err != nil || rep.Status != "completed" {
		t.Fatalf("run: %+v %v", rep, err)
	}
	checkAgyRecords(t, data, false)
	if exists(filepath.Join(RunDir(agentRoot, address, testGroupKey, rep.ID), agyLogFileName)) {
		t.Error("the log must go with the record")
	}
	last, err := os.ReadFile(filepath.Join(data, "cache", "last_conversations.json"))
	if err != nil || strings.Contains(string(last), agyRunID) || !strings.Contains(string(last), agyOtherID) {
		t.Errorf("last conversations: %s %v", last, err)
	}
	if log := strings.Join(lines, "\n"); strings.Contains(log, "warning") {
		t.Errorf("unexpected warning:\n%s", log)
	}
}

func TestAgyRecordRemovedAfterCanceledRun(t *testing.T) {
	data := fakeAgy(t, "", true)
	db, mailsRoot, agentRoot, address := newTestIndex(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		waiting := filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "waiting")
		for i := 0; i < 500 && !exists(waiting); i++ {
			time.Sleep(10 * time.Millisecond)
		}
	}()
	rep, err := AnalyzeGroup(ctx, AnalyzeInput{
		MailsRoot: mailsRoot, AgentRoot: agentRoot, Address: address, Index: db, GroupKey: testGroupKey, Provider: "agy",
	}, nil)
	if err != nil || rep.Status != "error" || !strings.HasPrefix(rep.ErrorMessage, canceledPrefix) {
		t.Fatalf("run: %+v %v", rep, err)
	}
	checkAgyRecords(t, data, false)
}

func TestRemoveLeftRecords(t *testing.T) {
	data := fakeAgy(t, cannedSuccess, false)
	broken := filepath.Join(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0], "broken")
	if err := os.WriteFile(broken, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, mailsRoot, agentRoot, address := newTestIndex(t)
	var lines []string
	rep, err := AnalyzeGroup(context.Background(), AnalyzeInput{
		MailsRoot: mailsRoot, AgentRoot: agentRoot, Address: address, Index: db, GroupKey: testGroupKey, Provider: "agy",
	}, func(s string) { lines = append(lines, s) })
	if err != nil || rep.Status != "completed" {
		t.Fatalf("a record that stays must not fail the run: %+v %v", rep, err)
	}
	if log := strings.Join(lines, "\n"); !strings.Contains(log, "warning: could not remove the record Antigravity keeps of the run") ||
		!strings.Contains(log, "database is locked") {
		t.Errorf("no warning:\n%s", log)
	}
	checkAgyRecords(t, data, true)
	if n, err := RemoveLeftRecords(context.Background(), agentRoot, address); n != 0 || err == nil {
		t.Errorf("still broken: %d, %v", n, err)
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}

	// A run that is still going on keeps its record.
	dir := RunDir(agentRoot, address, testGroupKey, rep.ID)
	result := filepath.Join(dir, ResultFileName)
	if err := os.Remove(result); err != nil {
		t.Fatal(err)
	}
	if n, err := RemoveLeftRecords(context.Background(), agentRoot, address); n != 0 || err != nil {
		t.Errorf("running: %d, %v", n, err)
	}
	checkAgyRecords(t, data, true)

	// A run that was killed long ago has ended; its workspace keeps its age.
	stamp := time.Now().Add(-2 * recordAbandonedAfter).Truncate(time.Second)
	if err := os.Chtimes(dir, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if n, err := RemoveLeftRecords(context.Background(), agentRoot, address); n != 1 || err != nil {
		t.Errorf("abandoned: %d, %v", n, err)
	}
	checkAgyRecords(t, data, false)
	if info, err := os.Stat(dir); err != nil || !info.ModTime().Equal(stamp) {
		t.Errorf("the age of the workspace changed: %v %v", info, err)
	}
	if n, err := RemoveLeftRecords(context.Background(), agentRoot, address); n != 0 || err != nil {
		t.Errorf("nothing left: %d, %v", n, err)
	}
	if n, err := RemoveLeftRecords(context.Background(), agentRoot, "nobody@example.com"); n != 0 || err != nil {
		t.Errorf("no workspaces: %d, %v", n, err)
	}
}

func TestAgyRecordNotFound(t *testing.T) {
	data := fakeAgy(t, "", false)
	dir := t.TempDir()
	p := agyProvider{}
	if found, err := p.RemoveRecord(context.Background(), dir); found || err != nil {
		t.Errorf("no log: %v, %v", found, err)
	}
	if err := removeRecord(context.Background(), p, dir, true); err == nil {
		t.Error("an answer without a trace of a record must be reported")
	}
	// Only a line of the log itself names the conversation.
	text := "Created conversation " + agyOtherID + "\nI1223 11:16:52.1 1 printmode.go:221] Print mode: starting\n"
	if err := os.WriteFile(filepath.Join(dir, agyLogFileName), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if found, err := p.RemoveRecord(context.Background(), dir); found || err != nil {
		t.Errorf("no conversation: %v, %v", found, err)
	}
	if !exists(filepath.Join(data, "brain", agyOtherID)) {
		t.Error("the conversation of the user was deleted")
	}
}

// TestNoRecordOptions: codex and claude are told not to record a run and not to
// run the hooks of the user; agy keeps the log that names its record.
func TestNoRecordOptions(t *testing.T) {
	for name, want := range map[string][]string{
		"codex":  {"--ephemeral", "features.hooks=false"},
		"claude": {"--no-session-persistence", `"disableAllHooks":true`},
		"agy":    {"--no-server", "{cwd}/" + agyLogFileName},
	} {
		p, _ := lookupProvider(name)
		args := strings.Join(p.Command(), " ")
		for _, w := range want {
			if !strings.Contains(args, w) {
				t.Errorf("%s: %q is missing in %s", name, w, args)
			}
		}
	}
}
