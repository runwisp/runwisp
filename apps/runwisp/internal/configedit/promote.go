// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"fmt"
	"os"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// Promotion moves a staged or cron-sourced task into the operator's own
// runwisp.toml, byte for byte, so nothing the daemon runs changes.
//
// A cron-sourced task gets the block the live loader rendered. RunWisp then no
// longer holds it for cron, so its crontab line is commented out in the same
// transaction, or both would fire it.
//
// The crontab is written before the root config. A hard kill between the two
// renames can't be rolled back; in this order it leaves the job commented out
// but not yet in root, which is visible and recoverable, rather than firing
// twice.

type UnknownEntryError struct{ Name string }

func (e *UnknownEntryError) Error() string { return fmt.Sprintf("no task named %q", e.Name) }

// NotStagedError reports a name that is already native. File is "" when the
// entry is generated from a compose project.
type NotStagedError struct {
	Name string
	File string
}

func (e *NotStagedError) Error() string {
	if e.File == "" {
		return fmt.Sprintf("%q is not staged", e.Name)
	}
	return fmt.Sprintf("%q is not staged; it is defined in %s", e.Name, e.File)
}

// PromotableNames returns the staged and cron-sourced entries in config order.
// It keys off Task.Source, so a new provenance needs no change here.
func PromotableNames(cfg *config.Config) []string {
	var names []string
	for i := range cfg.Tasks {
		if cfg.Tasks[i].Source.Promotable() {
			names = append(names, cfg.Tasks[i].Name)
		}
	}
	return names
}

// Select resolves a promote request against the loaded config, without touching
// disk. An unknown or already native name is an error rather than skipped: the
// operator asked for it by name.
func Select(cfg *config.Config, names []string, all bool) ([]string, error) {
	if all {
		return PromotableNames(cfg), nil
	}

	staged := PromotableNames(cfg)
	out := make([]string, 0, len(names))
	for _, name := range names {
		if !slices.Contains(staged, name) {
			return nil, notPromotable(cfg, name)
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func notPromotable(cfg *config.Config, name string) error {
	for i := range cfg.Tasks {
		if cfg.Tasks[i].Name == name {
			return &NotStagedError{Name: name, File: cfg.OriginFile(name)}
		}
	}
	return &UnknownEntryError{Name: name}
}

// PromoteRequest describes one promotion. Names must come from Select.
type PromoteRequest struct {
	Layout Layout
	Names  []string
	// Config is the loaded config the names came from.
	Config *config.Config
}

type PromoteResult struct {
	// Promoted are the appended blocks, in staging-file order.
	Promoted []Block
	// StagingRemoved is true when the staging file held nothing else and was
	// deleted.
	StagingRemoved  bool
	CronCommentOuts []CronCommentOut
}

// PreviewBlocks resolves a promotion without writing. Promote builds on it, so a
// --dry-run can't drift from the real move. remaining is what stays in the
// staging file, nil when nothing staged was selected: a cron-only promotion must
// not rewrite it.
func PreviewBlocks(layout Layout, names []string, cfg *config.Config) (remaining []byte, blocks []Block, err error) {
	stagedSel, cronSel := splitByProvenance(names, cfg)

	for _, name := range cronSel {
		text, _ := cfg.CronBlockTOML(name)
		blocks = append(blocks, Block{Name: name, Table: "tasks", Text: text})
	}
	if len(stagedSel) == 0 {
		return nil, blocks, nil
	}

	staging, err := os.ReadFile(layout.StagingPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", layout.StagingPath, err)
	}
	remaining, staged, err := ExtractBlocks(staging, stagedSel)
	if err != nil {
		return nil, nil, err
	}
	return remaining, append(staged, blocks...), nil
}

// splitByProvenance keeps the caller's order. Only a name with a rendered cron
// block counts as cron; anything else takes the staging path, which fails with a
// clear error.
func splitByProvenance(names []string, cfg *config.Config) (staged, cron []string) {
	for _, name := range names {
		if _, ok := cfg.CronBlockTOML(name); ok {
			cron = append(cron, name)
			continue
		}
		staged = append(staged, name)
	}
	return staged, cron
}

// Promote moves the entries as one transaction gated on the merged config still
// loading. On any failure both files are left as they were. The config loaded
// before, so a gate failure is always a *ConflictError.
func Promote(req PromoteRequest) (PromoteResult, error) {
	var res PromoteResult
	if len(req.Names) == 0 {
		return res, nil
	}

	_, cronNames := splitByProvenance(req.Names, req.Config)
	var cronEdits map[string][]byte
	if len(cronNames) > 0 {
		commentOuts, edits, err := PlanCronCommentOuts(cronNames, req.Config, req.Layout.RootPath)
		if err != nil {
			return res, err
		}
		res.CronCommentOuts = commentOuts
		cronEdits = edits
	}

	remaining, blocks, err := PreviewBlocks(req.Layout, req.Names, req.Config)
	if err != nil {
		return res, err
	}
	root, err := os.ReadFile(req.Layout.RootPath)
	if err != nil {
		return res, fmt.Errorf("read %s: %w", req.Layout.RootPath, err)
	}
	res.Promoted = blocks

	txn := New()
	// Before the root config; see the top of this file for why.
	for file, data := range cronEdits {
		txn.WritePreservingOwner(file, data)
	}
	txn.Write(req.Layout.RootPath, AppendBlocks(root, blocks), DefaultPerm)
	// nil means a cron-only promotion, which leaves the staging file alone.
	if remaining != nil {
		res.StagingRemoved = !HasEntries(remaining)
		if res.StagingRemoved {
			txn.Remove(req.Layout.StagingPath)
		} else {
			txn.Write(req.Layout.StagingPath, remaining, DefaultPerm)
		}
	}

	if err := txn.Apply(loadGate(req.Layout.RootPath)); err != nil {
		return PromoteResult{}, err
	}
	return res, nil
}
