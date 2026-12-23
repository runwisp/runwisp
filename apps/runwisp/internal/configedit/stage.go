// SPDX-FileCopyrightText: PoppyCake, s.r.o.
// SPDX-License-Identifier: GPL-3.0-or-later

package configedit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/runwisp/runwisp/apps/runwisp/internal/config"
)

// Layout is the root config the operator owns plus the machine-owned staging
// file next to it.
type Layout struct {
	RootPath    string
	StagingPath string
}

func NewLayout(rootPath string) Layout {
	return Layout{
		RootPath:    rootPath,
		StagingPath: config.StagingFilePath(filepath.Dir(rootPath)),
	}
}

// RootOutcome is what Stage did to the root config.
type RootOutcome int

const (
	RootCreated RootOutcome = iota
	RootWired
	// RootAlreadyIncluded: the root covered runwisp.d and was not touched.
	RootAlreadyIncluded
)

type StageRequest struct {
	Layout Layout
	// Staging is this import's TOML. Entries staged under other names are
	// kept, see mergeStaging.
	Staging []byte
}

type StageResult struct {
	StagingPath string
	Root        RootOutcome
	// PreLoadErr is the root's load error from before the write. Only
	// PlanStage returns one; a real Stage fails with a *PreexistingError.
	PreLoadErr error
	// Kept are the staged entries left in place, Replaced the ones this import
	// overwrote.
	Kept, Replaced []string
}

// ConflictError means the write made a loadable config stop loading, usually a
// task name defined twice. The write was rolled back.
type ConflictError struct{ Err error }

func (e *ConflictError) Error() string { return "config conflict: " + e.Err.Error() }
func (e *ConflictError) Unwrap() error { return e.Err }

// loadGate is the Txn.Apply gate every config edit shares.
func loadGate(path string) func() error {
	return func() error {
		if _, err := config.Load(path); err != nil {
			return &ConflictError{Err: err}
		}
		return nil
	}
}

// PreexistingError means the root config failed to load before this write.
// Calling that a conflict would send the operator looking in the wrong place.
type PreexistingError struct{ Err error }

func (e *PreexistingError) Error() string { return "config already invalid: " + e.Err.Error() }
func (e *PreexistingError) Unwrap() error { return e.Err }

// Stage merges the import into the staging file and makes the root config load
// it, creating or wiring the root if needed. Both files go through one Txn, so a
// rejected write can't leave staged tasks that load nowhere.
//
// It fails with ErrIncludeNeedsManualWiring, *ConflictError or
// *PreexistingError.
func Stage(req StageRequest) (StageResult, error) {
	res := StageResult{StagingPath: req.Layout.StagingPath}

	plan, err := planRoot(req.Layout.RootPath)
	if err != nil {
		return res, err
	}
	res.Root = plan.outcome
	res.PreLoadErr = plan.preLoadErr
	merged, err := mergeStaging(req.Layout.StagingPath, req.Staging, &res)
	if err != nil {
		return res, err
	}

	txn := New()
	txn.Write(req.Layout.StagingPath, merged, DefaultPerm)
	if plan.bytes != nil {
		txn.Write(req.Layout.RootPath, plan.bytes, DefaultPerm)
	}

	err = txn.Apply(func() error {
		err := loadGate(req.Layout.RootPath)()
		if err != nil && plan.preLoadErr != nil {
			return &PreexistingError{Err: plan.preLoadErr}
		}
		return err
	})
	return res, err
}

// PlanStage reports what Stage would do, through the same planning step, without
// writing. It can't tell whether the merged config loads, only whether the root
// does today (PreLoadErr).
func PlanStage(layout Layout, staging []byte) (StageResult, error) {
	res := StageResult{StagingPath: layout.StagingPath}
	plan, err := planRoot(layout.RootPath)
	if err != nil {
		return res, err
	}
	res.Root = plan.outcome
	res.PreLoadErr = plan.preLoadErr
	_, err = mergeStaging(layout.StagingPath, staging, &res)
	return res, err
}

// mergeStaging puts the incoming content first, then every staged entry whose
// name the import doesn't use, so imports accumulate. It records both lists on
// res.
func mergeStaging(path string, incoming []byte, res *StageResult) ([]byte, error) {
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return incoming, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	fresh := EntryNames(incoming)
	for _, name := range EntryNames(old) {
		if slices.Contains(fresh, name) {
			res.Replaced = append(res.Replaced, name)
		} else {
			res.Kept = append(res.Kept, name)
		}
	}
	if len(res.Kept) == 0 {
		return incoming, nil
	}
	_, blocks, err := ExtractBlocks(old, res.Kept)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return AppendBlocks(incoming, blocks), nil
}

type rootPlan struct {
	// bytes is nil when the root needs no change.
	bytes   []byte
	outcome RootOutcome
	// preLoadErr is the root's load error from before the write.
	preLoadErr error
}

func planRoot(rootPath string) (rootPlan, error) {
	orig, err := os.ReadFile(rootPath)
	if errors.Is(err, os.ErrNotExist) {
		return rootPlan{bytes: []byte(config.TwoTierRootConfig), outcome: RootCreated}, nil
	}
	if err != nil {
		return rootPlan{}, fmt.Errorf("read %s: %w", rootPath, err)
	}

	plan := rootPlan{}
	// Load before writing, so a config that was already broken isn't blamed on
	// the import.
	if _, loadErr := config.Load(rootPath); loadErr != nil {
		plan.preLoadErr = loadErr
	}

	wired, changed, err := EnsureStagingInclude(orig, filepath.Dir(rootPath))
	if err != nil {
		return rootPlan{}, err
	}
	if !changed {
		plan.outcome = RootAlreadyIncluded
		return plan, nil
	}
	plan.bytes, plan.outcome = wired, RootWired
	return plan, nil
}
