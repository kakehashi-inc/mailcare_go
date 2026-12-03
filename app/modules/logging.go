package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Output writes the log records and the error messages of the process.
//
// A log record is one line "YYYY-MM-DD HH:MM:SS LEVEL message" in local
// time; the attributes of the record follow the message as " key=value"
// (a value that is empty or holds a space, a quote, an equals sign or a
// control character is quoted). Records below Warn go to stdout, records from
// Warn up to stderr. An error message is "Error: <message>" on stderr.
//
// In JSON mode the records below Warn are dropped; the other records and the
// error messages go to stderr as one JSON object per line:
// {"time":"YYYY-MM-DD HH:MM:SS","level":"WARN","message":"..."} and
// {"error":"..."}.
//
// Writes are serialized, so lines of concurrent records never interleave.
type Output struct {
	mu     sync.Mutex
	stdout io.Writer
	stderr io.Writer
	asJSON bool
}

// NewOutput returns an Output writing to stdout and stderr, in JSON mode when
// asJSON is true.
func NewOutput(stdout, stderr io.Writer, asJSON bool) *Output {
	return &Output{stdout: stdout, stderr: stderr, asJSON: asJSON}
}

// InstallOutput creates an Output over os.Stdout and os.Stderr, makes it the
// output of the default slog logger and returns it. Lines written through the
// default logger of the log package reach it as Warn records.
func InstallOutput(asJSON bool) *Output {
	o := NewOutput(os.Stdout, os.Stderr, asJSON)
	slog.SetDefault(slog.New(o.Handler()))
	slog.SetLogLoggerLevel(slog.LevelWarn)
	return o
}

// Handler returns a slog.Handler that writes the records to o.
func (o *Output) Handler() slog.Handler {
	return &logHandler{out: o}
}

// Error writes an error message to stderr.
func (o *Output) Error(msg string) {
	if o.asJSON {
		_ = o.write(o.stderr, jsonLine(errorLine{Error: msg}))
		return
	}
	_ = o.write(o.stderr, []byte("Error: "+msg+"\n"))
}

// minLevel is the lowest level written: Warn in JSON mode, Info otherwise.
func (o *Output) minLevel() slog.Level {
	if o.asJSON {
		return slog.LevelWarn
	}
	return slog.LevelInfo
}

// record writes one log record whose message already carries its
// attributes.
func (o *Output) record(t time.Time, level slog.Level, msg string) error {
	stamp := t.Local().Format(cliTimeFmt)
	w := o.stdout
	if level >= slog.LevelWarn {
		w = o.stderr
	}
	if o.asJSON {
		return o.write(w, jsonLine(logLine{Time: stamp, Level: level.String(), Message: msg}))
	}
	return o.write(w, []byte(stamp+" "+level.String()+" "+msg+"\n"))
}

func (o *Output) write(w io.Writer, line []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, err := w.Write(line)
	return err
}

// errorLine and logLine are the JSON forms of an error message and of a log
// record.
type errorLine struct {
	Error string `json:"error"`
}

type logLine struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

// jsonLine encodes v as one line of JSON. The text is plain text, not HTML,
// so <, > and & are left as they are.
func jsonLine(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v) // errorLine and logLine hold only strings, which always encode
	return b.Bytes()
}

// logHandler is the slog.Handler of an Output. attrs holds the attributes
// given to WithAttrs, already rendered; group is the prefix of the keys
// ("a.b." inside the groups a and b).
type logHandler struct {
	out   *Output
	attrs string
	group string
}

func (h *logHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.out.minLevel()
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	if !h.Enabled(ctx, r.Level) {
		return nil
	}
	var b strings.Builder
	b.WriteString(r.Message)
	b.WriteString(h.attrs)
	r.Attrs(func(a slog.Attr) bool {
		appendAttr(&b, h.group, a)
		return true
	})
	t := r.Time
	if t.IsZero() {
		t = time.Now()
	}
	return h.out.record(t, r.Level, b.String())
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	var b strings.Builder
	b.WriteString(h.attrs)
	for _, a := range attrs {
		appendAttr(&b, h.group, a)
	}
	return &logHandler{out: h.out, attrs: b.String(), group: h.group}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	return &logHandler{out: h.out, attrs: h.attrs, group: h.group + name + "."}
}

// appendAttr renders an attribute as " key=value", the keys inside a group
// prefixed with the group name and a dot. An empty attribute or group is
// left out.
func appendAttr(b *strings.Builder, group string, a slog.Attr) {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup {
		prefix := group
		if a.Key != "" {
			prefix += a.Key + "."
		}
		for _, member := range a.Value.Group() {
			appendAttr(b, prefix, member)
		}
		return
	}
	b.WriteString(" ")
	b.WriteString(group)
	b.WriteString(a.Key)
	b.WriteString("=")
	b.WriteString(attrText(a.Value))
}

// attrText renders an attribute value, quoted when it is empty or holds a
// space, a quote, an equals sign or a control character.
func attrText(v slog.Value) string {
	s := v.String()
	if s == "" || strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '"' || r == '=' || !unicode.IsPrint(r)
	}) {
		return strconv.Quote(s)
	}
	return s
}
