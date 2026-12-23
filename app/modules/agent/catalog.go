package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"mailcare/app/modules/wording"
)

// Model catalogs.
//
// ModelLister is an optional Provider extension: a provider whose CLI can be
// asked which models it offers implements it. RefreshModels asks the CLI and
// keeps the answer in memory; from then on the reference models and the
// reasoning levels of the provider come from it instead of from
// ModelSelector.Models and ReasoningSelector.ReasoningLevels. Nothing else
// starts a CLI to list models.

// ModelLister is implemented by providers whose CLI can list its models.
type ModelLister interface {
	// ListModels asks the CLI (which may ask its server) for its models.
	ListModels(ctx context.Context) (Catalog, error)
}

// Catalog is what an agent CLI offers.
type Catalog struct {
	Models []CatalogModel
	// DefaultLevels are the reasoning levels that can be set while no model
	// is named; nil when the CLI does not tell.
	DefaultLevels []string
}

// CatalogModel is one model of a Catalog.
type CatalogModel struct {
	Name string
	// Levels are the reasoning levels the model accepts, in the order of the
	// CLI: empty when it accepts none, nil when the CLI does not tell.
	Levels []string
	// Hidden models are accepted but not offered for reference.
	Hidden bool
}

// catalogTimeout bounds one question to a CLI. A CLI without a valid sign-in
// may wait for one instead of ending.
const catalogTimeout = 30 * time.Second

var (
	catalogMu sync.Mutex
	catalogs  = map[string]Catalog{} // provider name -> the last answer
)

// catalogOf returns the last answer of the CLI of a provider.
func catalogOf(name string) (Catalog, bool) {
	catalogMu.Lock()
	defer catalogMu.Unlock()
	c, ok := catalogs[name]
	return c, ok
}

// RefreshModels asks the CLI of the named provider for its models and returns
// the status of the provider. When the CLI cannot be asked, the status holds
// what was known before and the error says why. An unknown provider is refused
// with a message (package wording).
func RefreshModels(ctx context.Context, name string) (ProviderStatus, error) {
	p, ok := providerByName[name]
	if !ok {
		return ProviderStatus{}, wording.New("validation.agent.providerUnknown", fmt.Sprintf("unknown agent provider %q", name))
	}
	l, ok := p.(ModelLister)
	if !ok {
		return providerStatus(p), nil
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	c, err := l.ListModels(ctx)
	if err == nil {
		if c = usableCatalog(c); len(c.Models) == 0 {
			err = errors.New("the CLI listed no models")
		}
	}
	if err != nil {
		return providerStatus(p), fmt.Errorf("list the models of %s: %w", p.Label(), err)
	}
	catalogMu.Lock()
	catalogs[name] = c
	catalogMu.Unlock()
	return providerStatus(p), nil
}

// usableCatalog drops the models and levels that cannot be saved as settings.
func usableCatalog(c Catalog) Catalog {
	usable := func(levels []string) []string {
		if levels == nil {
			return nil
		}
		out := []string{}
		for _, l := range levels {
			if l != "" && ValidateReasoningEffort(l) == nil {
				out = append(out, l)
			}
		}
		return out
	}
	out := Catalog{DefaultLevels: usable(c.DefaultLevels)}
	for _, m := range c.Models {
		if m.Name != "" && ValidateModel(m.Name) == nil {
			m.Levels = usable(m.Levels)
			out.Models = append(out.Models, m)
		}
	}
	return out
}

// names returns the models offered for reference.
func (c Catalog) names() []string {
	var out []string
	for _, m := range c.Models {
		if !m.Hidden {
			out = append(out, m.Name)
		}
	}
	return out
}

// levels returns the catalog in the form of ReasoningSelector.ReasoningLevels.
func (c Catalog) levels() map[string][]string {
	out := map[string][]string{}
	if c.DefaultLevels != nil {
		out[""] = c.DefaultLevels
	}
	for _, m := range c.Models {
		if m.Levels != nil {
			out[m.Name] = m.Levels
		}
	}
	return out
}

// commonLevels returns the levels every model that accepts any has in common,
// in the order of the first such model (empty when there is none).
func commonLevels(models []CatalogModel) []string {
	common := []string{}
	first := true
	for _, m := range models {
		if len(m.Levels) == 0 || m.Hidden {
			continue
		}
		if first {
			common, first = slices.Clone(m.Levels), false
			continue
		}
		common = slices.DeleteFunc(common, func(l string) bool { return !slices.Contains(m.Levels, l) })
	}
	return common
}

// askCLI runs an agent CLI in an empty directory with input on stdin and
// returns its standard output. The error carries the last line the CLI wrote
// to standard error.
func askCLI(ctx context.Context, argv []string, input string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "mailcare-models-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(input)
	// A process the CLI left behind must not hold the answer back.
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if last := strings.TrimSpace(lines[len(lines)-1]); last != "" {
			return nil, fmt.Errorf("%w: %s", err, last)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}
