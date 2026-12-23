package agent

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"mailcare/app/modules/wording"
)

// listingFake is a provider whose CLI lists models.
type listingFake struct {
	fakeProvider
	catalog Catalog
	err     error
}

func (*listingFake) ModelOption() string             { return "--model" }
func (*listingFake) ModelArgs(m string) []string     { return []string{"--model", m} }
func (*listingFake) Models() []string                { return []string{"static"} }
func (*listingFake) ReasoningOption() string         { return "--effort" }
func (*listingFake) ReasoningArgs(l string) []string { return []string{"--effort", l} }
func (*listingFake) ReasoningLevels() map[string][]string {
	return map[string][]string{"static": {"low"}}
}
func (f *listingFake) ListModels(context.Context) (Catalog, error) { return f.catalog, f.err }

func registerListing(t *testing.T, f *listingFake) {
	t.Helper()
	registerFake(t, f)
	prev := maps.Clone(catalogs)
	t.Cleanup(func() { catalogs = prev })
}

func TestRefreshModels(t *testing.T) {
	f := &listingFake{fakeProvider: fakeProvider{name: "lister", command: []string{"lister"}}, err: errors.New("not signed in")}
	registerListing(t, f)
	// Until the CLI answers, what the provider knows by itself is used.
	st, err := RefreshModels(context.Background(), "lister")
	if err == nil || !slices.Equal(st.Models, []string{"static"}) || CheckReasoningEffort("lister", "", "high") == nil {
		t.Errorf("without an answer: %+v, %v", st, err)
	}
	f.err = nil
	if _, err := RefreshModels(context.Background(), "lister"); err == nil {
		t.Error("an empty list is a failure")
	}
	f.catalog = Catalog{DefaultLevels: []string{"high", "Bad Level"}, Models: []CatalogModel{
		{Name: "big", Levels: []string{"low", "high"}}, {Name: "plain", Levels: []string{}}, {Name: "untold"},
		{Name: "secret", Levels: []string{"max"}, Hidden: true}, {Name: "big[1m]", Levels: []string{"low"}}}}
	st, err = RefreshModels(context.Background(), "lister")
	if err != nil || !slices.Equal(st.Models, []string{"big", "plain", "untold"}) || len(st.ReasoningLevels) != 4 {
		t.Fatalf("after the answer: %+v, %v", st, err)
	}
	for _, c := range []struct {
		model, level string
		ok           bool
	}{
		{"", "high", true},
		{"", "low", false}, // the default model does not accept it
		{"big", "low", true},
		{"big", "max", false},
		{"plain", "low", false}, // accepts no level at all
		{"plain", "", true},
		{"untold", "low", true}, // the CLI does not tell
		{"secret", "max", true},
		{"unlisted", "low", true},
	} {
		if err := CheckReasoningEffort("lister", c.model, c.level); (err == nil) != c.ok {
			t.Errorf("CheckReasoningEffort(%q, %q) = %v, want ok=%v", c.model, c.level, err, c.ok)
		}
	}
	// A later failure keeps the last answer.
	f.err = errors.New("offline")
	if st, err := RefreshModels(context.Background(), "lister"); err == nil || !slices.Contains(st.Models, "big") {
		t.Errorf("after a failure: %+v, %v", st, err)
	}
	if _, err := RefreshModels(context.Background(), "nope"); err == nil {
		t.Error("an unknown provider must be refused")
	} else if _, ok := wording.As(err); !ok {
		t.Errorf("the refusal must be a message: %v", err)
	}
}

func TestAskCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	out, err := askCLI(context.Background(), []string{"/bin/sh", "-c", "cat; pwd; echo note >&2"}, "question\n")
	lines := strings.Split(string(out), "\n")
	if err != nil || len(lines) != 3 || lines[0] != "question" {
		t.Fatalf("output %q, %v", out, err)
	}
	if !strings.HasPrefix(filepath.Base(lines[1]), "mailcare-models-") {
		t.Errorf("the CLI must run in a directory of its own, ran in %s", lines[1])
	}
	if _, err := askCLI(context.Background(), []string{"/bin/sh", "-c", "echo first >&2; echo Not signed in >&2; exit 1"}, ""); err == nil ||
		err.Error() != "exit status 1: Not signed in" {
		t.Errorf("error = %v", err)
	}
	if _, err := askCLI(context.Background(), []string{"definitely-not-a-real-binary-mlc"}, ""); err == nil {
		t.Error("a missing CLI must be an error")
	}
}
