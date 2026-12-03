package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// logLinePattern matches one text log line: local time, level and message.
var logLinePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} (DEBUG|INFO|WARN|ERROR) \S`)

// handleAll hands each record to h as a slog.Logger would.
func handleAll(t *testing.T, h slog.Handler, records ...slog.Record) {
	t.Helper()
	for _, r := range records {
		if !h.Enabled(context.Background(), r.Level) {
			continue
		}
		if err := h.Handle(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
}

// TestOutputTextLog: a record is one line "YYYY-MM-DD HH:MM:SS LEVEL
// message" in local time with the message as it is; Info goes to stdout,
// Warn and Error to stderr, Debug is not written.
func TestOutputTextLog(t *testing.T) {
	var stdout, stderr bytes.Buffer
	h := NewOutput(&stdout, &stderr, false).Handler()
	at := time.Date(2026, 12, 3, 4, 5, 6, 0, time.Local)
	handleAll(t, h,
		slog.NewRecord(at, slog.LevelDebug, "debug detail", 0),
		slog.NewRecord(at, slog.LevelInfo, `Default token set to "default"`, 0),
		slog.NewRecord(at, slog.LevelWarn, "warning: could not restrict x: denied", 0),
		slog.NewRecord(at, slog.LevelError, "failed to finish job 7: disk full", 0),
	)
	if want := "2026-12-03 04:05:06 INFO Default token set to \"default\"\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if want := "2026-12-03 04:05:06 WARN warning: could not restrict x: denied\n" +
		"2026-12-03 04:05:06 ERROR failed to finish job 7: disk full\n"; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
	if h.Enabled(context.Background(), slog.LevelDebug) || !h.Enabled(context.Background(), slog.LevelInfo) {
		t.Error("text mode writes from Info up")
	}
}

// TestOutputAttributes: the attributes follow the message as " key=value",
// the keys of a group prefixed with its name; a value with a space, a quote
// or an equals sign, and an empty one, is quoted; empty attributes and
// groups are left out.
func TestOutputAttributes(t *testing.T) {
	var stdout, stderr bytes.Buffer
	logger := slog.New(NewOutput(&stdout, &stderr, false).Handler())
	logger.With("mailbox", "ops@example.test").WithGroup("job").Info("queued sync",
		"id", 7, "note", "two words", "expr", "a=b", "empty", "", slog.Group("none"), slog.Attr{})
	logger.WithGroup("unused").Warn("plain")
	lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
	if len(lines) != 1 || !logLinePattern.MatchString(lines[0]) ||
		!strings.HasSuffix(lines[0], ` INFO queued sync mailbox=ops@example.test job.id=7 job.note="two words" job.expr="a=b" job.empty=""`) {
		t.Errorf("stdout:\n%s", stdout.String())
	}
	if !strings.HasSuffix(stderr.String(), " WARN plain\n") || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("stderr:\n%s", stderr.String())
	}
}

// TestOutputJSONLog: in JSON mode Info and below are dropped and Warn and
// Error go to stderr as one JSON object per line; HTML characters stay as
// they are.
func TestOutputJSONLog(t *testing.T) {
	var stdout, stderr bytes.Buffer
	h := NewOutput(&stdout, &stderr, true).Handler()
	at := time.Date(2026, 12, 3, 4, 5, 6, 0, time.Local)
	warn := slog.NewRecord(at, slog.LevelWarn, `ignoring invalid saved check_times "<x> & y"`, 0)
	warn.AddAttrs(slog.String("key", "check_times"))
	handleAll(t, h,
		slog.NewRecord(at, slog.LevelInfo, "applied migration 0001_init.sql", 0),
		warn,
		slog.NewRecord(at, slog.LevelError, "failed to persist setting workers: locked", 0),
	)
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want nothing", stdout.String())
	}
	want := `{"time":"2026-12-03 04:05:06","level":"WARN","message":"ignoring invalid saved check_times \"<x> & y\" key=check_times"}` + "\n" +
		`{"time":"2026-12-03 04:05:06","level":"ERROR","message":"failed to persist setting workers: locked"}` + "\n"
	if stderr.String() != want {
		t.Errorf("stderr =\n%s\nwant\n%s", stderr.String(), want)
	}
	for _, line := range strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n") {
		var v map[string]string
		if err := json.Unmarshal([]byte(line), &v); err != nil || len(v) != 3 {
			t.Errorf("line %q: %v %v", line, v, err)
		}
	}
	if h.Enabled(context.Background(), slog.LevelInfo) || !h.Enabled(context.Background(), slog.LevelWarn) {
		t.Error("JSON mode writes from Warn up")
	}
}

// TestOutputError: an error message is "Error: <message>" on stderr, or
// {"error": "<message>"} in JSON mode.
func TestOutputError(t *testing.T) {
	msg := `mailbox "a@example.test" not found <&>`
	var stdout, stderr bytes.Buffer
	NewOutput(&stdout, &stderr, false).Error(msg)
	if want := "Error: " + msg + "\n"; stderr.String() != want || stdout.Len() != 0 {
		t.Errorf("text: stdout %q, stderr %q; want stderr %q", stdout.String(), stderr.String(), want)
	}
	stderr.Reset()
	NewOutput(&stdout, &stderr, true).Error(msg)
	if want := `{"error":"mailbox \"a@example.test\" not found <&>"}` + "\n"; stderr.String() != want || stdout.Len() != 0 {
		t.Errorf("JSON: stdout %q, stderr %q; want stderr %q", stdout.String(), stderr.String(), want)
	}
	var v map[string]string
	if err := json.Unmarshal(stderr.Bytes(), &v); err != nil || v["error"] != msg {
		t.Errorf("JSON error line does not decode to the message: %v %v", v, err)
	}
}

// unsafeWriter appends to a slice without any lock: concurrent writes that
// are not serialized lose lines (and trip the race detector).
type unsafeWriter struct{ data []byte }

func (w *unsafeWriter) Write(p []byte) (int, error) {
	w.data = append(w.data, p...)
	return len(p), nil
}

// TestOutputSerializesWrites: records logged at once from several goroutines
// arrive as whole lines, none lost.
func TestOutputSerializesWrites(t *testing.T) {
	var stdout, stderr unsafeWriter
	out := NewOutput(&stdout, &stderr, false)
	logger := slog.New(out.Handler())
	const goroutines, each = 8, 200
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				logger.Info(fmt.Sprintf("worker %d line %d", g, i))
				logger.Warn(fmt.Sprintf("worker %d warning %d", g, i))
				if i%50 == 0 {
					out.Error(fmt.Sprintf("worker %d error %d", g, i))
				}
			}
		}()
	}
	wg.Wait()
	for name, w := range map[string]*unsafeWriter{"stdout": &stdout, "stderr": &stderr} {
		lines := strings.Split(strings.TrimSuffix(string(w.data), "\n"), "\n")
		want := goroutines * each
		if name == "stderr" {
			want += goroutines * (each / 50)
		}
		if len(lines) != want {
			t.Errorf("%s: %d lines, want %d", name, len(lines), want)
		}
		for _, line := range lines {
			if !logLinePattern.MatchString(line) && !strings.HasPrefix(line, "Error: worker ") {
				t.Errorf("%s: broken line %q", name, line)
				break
			}
		}
	}
}

// TestOutputLogLogger: a log.Logger bridged to the handler at Warn (the error
// log of the HTTP server) writes Warn lines to stderr.
func TestOutputLogLogger(t *testing.T) {
	var stdout, stderr bytes.Buffer
	l := slog.NewLogLogger(NewOutput(&stdout, &stderr, false).Handler(), slog.LevelWarn)
	l.Printf("http: Accept error: %v; retrying in 5ms", errors.New("too many open files"))
	if stdout.Len() != 0 || !logLinePattern.MatchString(stderr.String()) ||
		!strings.HasSuffix(stderr.String(), " WARN http: Accept error: too many open files; retrying in 5ms\n") {
		t.Errorf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

// TestPrintJSONEncodingError: a value that cannot be encoded is reported on
// stderr as a JSON error line, and nothing is printed on stdout.
func TestPrintJSONEncodingError(t *testing.T) {
	var stdout string
	stderr := captureStderr(t, func() {
		stdout = captureStdout(t, func() { printJSON(math.NaN()) })
	})
	if stdout != "" {
		t.Errorf("stdout = %q, want nothing", stdout)
	}
	if want := `{"error":"failed to marshal JSON: json: unsupported value: NaN"}` + "\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}
