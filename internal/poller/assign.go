package poller

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/gavinmcfall/mangarr/internal/classifier"
	"github.com/gavinmcfall/mangarr/internal/filer"
	"github.com/gavinmcfall/mangarr/internal/model"
)

var (
	ErrAssignmentUnavailable = errors.New("assignment unavailable")
	ErrBindingUnavailable    = errors.New("binding is missing or has no library path; reload and check Settings")
	ErrNotUnmatched          = errors.New("series is no longer unmatched; reload the page")
	ErrAssignmentRecovery    = errors.New("inspect the previous destination and restore missing source files; confirm recovery and retry the same destination")
	ErrAssignmentPlacement   = errors.New("filing failed; check Activity and inspect source and destination before retrying")
	ErrAssignmentSave        = errors.New("assignment not saved; files may already be placed. Check Activity and inspect both paths before retrying")
)

type AssignmentWriter interface {
	BeginSeriesAssignment(seriesID int64, previousRoot string, binding model.Binding) error
	SaveSeriesAssignment(seriesID int64, binding model.Binding, status model.Status) error
}

// AssignOne files an Unmatched series with the selected local binding, then
// saves the assignment. The database write cannot roll back file placement.
func (p *Poller) AssignOne(ctx context.Context, seriesID, bindingID int64, recoveryConfirmed bool) error {
	p.filingMu.Lock()
	defer p.filingMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.Store == nil || p.Assignments == nil || p.Bindings == nil || p.Filer == nil {
		return ErrAssignmentUnavailable
	}
	bindings, err := p.loadBindings()
	if err != nil {
		return fmt.Errorf("load bindings: %w", err)
	}
	binding, ok := bindings[bindingID]
	if bindingID <= 0 || !ok || strings.TrimSpace(binding.LibraryRoot) == "" {
		return ErrBindingUnavailable
	}
	s, err := p.Store.GetSeriesByID(seriesID)
	if err != nil {
		return fmt.Errorf("load series %d: %w", seriesID, err)
	}
	if s.Status != model.StatusUnmatched {
		return ErrNotUnmatched
	}
	if s.AssignmentRecoveryRoot != "" && (!recoveryConfirmed || s.AssignmentRecoveryRoot != binding.LibraryRoot) {
		return ErrAssignmentRecovery
	}

	// A retry after a move can have no source files. The shared filer treats
	// an empty walk as a no-op; do not save that as a new assignment.
	if err := requireAssignmentChapters(s.SourcePath); err != nil {
		p.recordAssignmentError(s, binding, "source check failed; inspect both paths before retry", err)
		return ErrAssignmentPlacement
	}
	if err := p.Assignments.BeginSeriesAssignment(s.ID, s.AssignmentRecoveryRoot, binding); err != nil {
		p.recordAssignmentError(s, binding, "could not record the recovery destination; no files placed", err)
		return errors.New("could not start assignment; no files were placed")
	}
	err = p.Filer.File(s, binding.LibraryRoot)
	var conflict *filer.ConflictError
	status := model.StatusFiled
	if err != nil {
		if !errors.As(err, &conflict) {
			p.recordAssignmentError(s, binding, "placement failed; earlier files may already be placed; inspect both paths before retry", err)
			return ErrAssignmentPlacement
		}
		status = model.StatusConflict
	}

	if err := p.Assignments.SaveSeriesAssignment(s.ID, binding, status); err != nil {
		if conflict != nil {
			p.logConflicts(s.Title, classifier.ViaManual, conflict)
		}
		p.recordAssignmentError(s, binding, "assignment not saved after placement; files may already be placed; inspect both paths before retry", err)
		return ErrAssignmentSave
	}
	if conflict != nil {
		p.logConflicts(s.Title, classifier.ViaManual, conflict)
	} else {
		p.recordActivityVia(s.Title, model.ActionFiled, classifier.ViaManual, fmt.Sprintf("filed into %s", binding.LibraryRoot))
	}
	if binding.KavitaLibID > 0 && p.Kavita != nil {
		if err := p.Kavita.ScanLibrary(binding.KavitaLibID); err != nil {
			p.recordActivityVia(s.Title, model.ActionError, classifier.ViaManual, fmt.Sprintf("kavita scan library %d: %v", binding.KavitaLibID, err))
		} else {
			p.recordActivityVia(s.Title, model.ActionScanTriggered, classifier.ViaManual, fmt.Sprintf("library %d", binding.KavitaLibID))
		}
	}
	return nil
}

func requireAssignmentChapters(source string) error {
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.EqualFold(filepath.Ext(entry.Name()), ".cbz") {
			return nil
		}
	}
	return errors.New("no CBZ files remain in the source")
}

func (p *Poller) recordAssignmentError(s model.Series, binding model.Binding, message string, err error) {
	detail := fmt.Sprintf("%s (series %d, source %q, binding %d, destination %q): %v", message, s.ID, s.SourcePath, binding.ID, binding.LibraryRoot, err)
	log.Printf("poller: %s", detail)
	p.recordActivityVia(s.Title, model.ActionError, classifier.ViaManual, detail)
}
