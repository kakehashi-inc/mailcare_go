package main

import (
	"strings"
	"testing"

	"github.com/alecthomas/kong"
)

// TestJSONRequested: the commands that have --json switch the logs and the
// errors to JSON only when it is given; the other commands never do.
func TestJSONRequested(t *testing.T) {
	for args, want := range map[string]bool{
		"user list --json":                     true,
		"mailbox list --json":                  true,
		"mailbox show ops@example.test --json": true,
		"token create --identifier ops --json": true,
		"token list --json":                    true,
		"token show ops --json":                true,
		"groups ops@example.test --json":       true,
		"groups ops@example.test KEY --json":   true,
		"schedule show --json":                 true,
		"settings show --json":                 true,
		"jobs --json":                          true,
		"jobs list --json":                     true,
		"--data-dir /tmp/x jobs --json":        true,
		"user list":                            false,
		"mailbox show ops@example.test":        false,
		"settings show":                        false,
		"jobs":                                 false,
		"settings set workers 3":               false,
		"sync --wait":                          false,
		"version":                              false,
	} {
		var cli CLI
		parser, err := kong.New(&cli, kongOptions()...)
		if err != nil {
			t.Fatal(err)
		}
		ctx, err := parser.Parse(strings.Fields(args))
		if err != nil {
			t.Fatalf("parse %q: %v", args, err)
		}
		if got := jsonRequested(ctx); got != want {
			t.Errorf("%q: jsonRequested = %v, want %v", args, got, want)
		}
	}
}
