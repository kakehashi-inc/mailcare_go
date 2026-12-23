package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"mailcare/app/modules/mailengine"
)

// Records of the agent CLIs.
//
// An agent CLI may record its runs, mail contents included, in the home
// directory of the OS user. A provider switches this off in Command() when the
// CLI has an option for it. RecordRemover is an optional Provider extension
// for a CLI without one: the record is deleted after the run.

// RecordRemover is implemented by providers whose CLI records every run.
type RecordRemover interface {
	// RemoveRecord deletes what the CLI recorded of the run with the
	// workspace dir, and nothing else. found is false when nothing tells of
	// a record. After an error the same call can be made again.
	RemoveRecord(ctx context.Context, dir string) (found bool, err error)
}

const (
	// recordTimeout bounds the removal of one record.
	recordTimeout = 60 * time.Second
	// recordAbandonedAfter is the age at which a run that wrote no result
	// counts as ended (the process running it was killed).
	recordAbandonedAfter = 24 * time.Hour
)

// removeRecord deletes the record of a run that has ended, also when ctx is
// canceled. answered tells that the CLI gave an answer: it then must have a
// record, so finding none is an error.
func removeRecord(ctx context.Context, p Provider, dir string, answered bool) error {
	r, ok := p.(RecordRemover)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	found, err := r.RemoveRecord(ctx, dir)
	if err == nil && !found && answered {
		err = errors.New("no trace of it was found")
	}
	if err != nil {
		return fmt.Errorf("remove the record %s keeps of the run: %w", p.Label(), err)
	}
	return nil
}

// RemoveLeftRecords deletes the records that are still there of the ended runs
// of one mailbox: the removal after the run failed, or the run was killed. A
// run has ended when its RESULT.log exists or its workspace has not changed for
// recordAbandonedAfter. It returns how many records were removed; the others
// are still processed when one fails, and the errors are returned joined.
func RemoveLeftRecords(ctx context.Context, agentRoot, address string) (removed int, err error) {
	if agentRoot == "" {
		return 0, errors.New("agent: no workspace root")
	}
	addressDir := filepath.Join(agentRoot, mailengine.SanitizeAddress(address))
	groups, err := os.ReadDir(addressDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	var errs []error
	for _, g := range groups {
		if !g.IsDir() {
			continue
		}
		groupDir := filepath.Join(addressDir, g.Name())
		runs, err := os.ReadDir(groupDir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, r := range runs {
			dir := filepath.Join(groupDir, r.Name())
			if !r.IsDir() || !runEnded(dir) {
				continue
			}
			info, err := r.Info()
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for _, p := range providers {
				p, ok := p.(RecordRemover)
				if !ok {
					continue
				}
				if ctx.Err() != nil {
					return removed, errors.Join(append(errs, ctx.Err())...)
				}
				one, cancel := context.WithTimeout(ctx, recordTimeout)
				found, err := p.RemoveRecord(one, dir)
				cancel()
				if err != nil {
					errs = append(errs, fmt.Errorf("remove the record of %s: %w", dir, err))
				} else if found {
					removed++
					// The retention of the workspace goes by its age.
					_ = os.Chtimes(dir, info.ModTime(), info.ModTime())
				}
			}
		}
	}
	return removed, errors.Join(errs...)
}

// runEnded reports whether the run with the workspace dir has ended.
func runEnded(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ResultFileName)); err == nil {
		return true
	}
	info, err := os.Stat(dir)
	return err == nil && time.Since(info.ModTime()) > recordAbandonedAfter
}
