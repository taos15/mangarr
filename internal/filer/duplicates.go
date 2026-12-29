package filer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gavinmcfall/mangarr/internal/model"
)

// Owner choices for a source file whose destination is already taken.
const (
	ChoiceNone     = "undecided"
	ChoiceSkip     = "skip"      // keep only the existing library file
	ChoiceKeepBoth = "keep_both" // file this one beside it under a distinct name
)

// Review holds the owner's choice and the last content comparison of a source
// file. Compared names the exact files compared; an empty Result means equal.
type Review struct{ Choice, Compared, Result string }

// Owner is the import recorded at a destination, seen from another source.
type Owner struct {
	Import
	SourceDir string
	Preferred bool // the asking source is linked to this one and preferred
}

// abandoned means neither end of the import exists, so nothing can be lost.
func (o *Owner) abandoned() bool {
	_, srcErr := os.Lstat(o.Source)
	_, dstErr := os.Lstat(o.Destination)
	return os.IsNotExist(srcErr) && os.IsNotExist(dstErr) && o.Recovery == ""
}

// keepBothPath names an alternate edition after its source folder and file.
func keepBothPath(dst, src string) string {
	ext := filepath.Ext(dst)
	name := strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))
	return fmt.Sprintf("%s [%s - %s]%s", strings.TrimSuffix(dst, ext), filepath.Base(filepath.Dir(filepath.Dir(src))), name, ext)
}

// contest settles a conflicting entry by owner choice or verified content.
// Matching names or numbers alone never settle it. Reports verified equality.
func contest(p *PlanEntry, review Review) bool {
	p.Choice = review.Choice
	if p.Choice == "" {
		p.Choice = ChoiceNone
	}
	if p.Choice == ChoiceSkip {
		p.Action, p.Error, p.Note = PlanSkip, "", "owner choice: keep the existing file"
		return false
	}
	rival := p.DstPath
	if _, err := os.Lstat(rival); os.IsNotExist(err) {
		rival = p.claimedBy
	}
	src, srcErr := importInfo(p.SrcPath)
	other, otherErr := importInfo(rival)
	if err := errors.Join(srcErr, otherErr); err != nil {
		p.Error += "; cannot compare: " + err.Error()
		return false
	}
	result := ""
	if !os.SameFile(src, other) {
		key := rival + "|" + identity(src) + "|" + identity(other)
		if review.Compared == key {
			result = review.Result
		} else {
			err := compareCBZ(p.SrcPath, rival, false)
			if err != nil {
				result = err.Error()
			}
			if (err == nil || errors.Is(err, errDifferentContent)) && identity(src) != "" {
				p.compared = &Review{Compared: key, Result: result}
			}
		}
	}
	if result != "" {
		p.Error += "; " + result
		return false
	}
	p.Action, p.Error, p.Note, p.Choice = PlanSkip, "", "verified duplicate of "+p.claimedBy, ""
	return true
}

// planOwned plans a file whose destination another source has imported.
func planOwned(p *PlanEntry, owner Owner, review Review) {
	src, srcErr := importInfo(p.SrcPath)
	dst, dstErr := importInfo(p.DstPath)
	old, oldErr := importInfo(owner.Source)
	if srcErr == nil && dstErr == nil && os.IsNotExist(oldErr) && owner.Recovery == "" && os.SameFile(src, dst) {
		record := Import{Source: p.SrcPath, Destination: p.DstPath, Title: owner.Title, Mode: model.ModeHardlink, Before: identity(src), After: identity(dst)}
		p.Action, p.Error, p.Note, p.Owner, p.adopt = PlanSkip, "", "source path changed; same file", "", &record
		return
	}
	if !contest(p, review) || !owner.Preferred {
		return
	}
	// Replace the library name only while the displaced file is still held at
	// its own download path, so an upgrade never removes the last copy.
	if !canExchange || p.Mode != model.ModeHardlink || owner.Mode != model.ModeHardlink || owner.Recovery != "" ||
		srcErr != nil || dstErr != nil || oldErr != nil || !os.SameFile(old, dst) || os.SameFile(src, dst) ||
		!sameDevice(src, dst) || !sameAccess(src, dst) {
		p.Note += "; preferred source cannot replace it safely, existing file kept"
		return
	}
	if err := keepsComicInfo(p.SrcPath, p.DstPath); err != nil {
		p.Note += "; existing file kept: " + err.Error()
		return
	}
	p.Action, p.Note = PlanUpgrade, "preferred source of a verified duplicate"
	p.upgrade = &Import{Source: p.SrcPath, Destination: p.DstPath, Title: owner.Title, Mode: model.ModeHardlink,
		After: identity(dst), Staged: owner.Source}
	p.previous = &owner
}

// A pending upgrade has no Before identity. Recovery is its staging path,
// Staged the previous owner's source and After the previous library file.
func pendingUpgrade(record Import) bool {
	return canExchange && record.Before == "" && record.Recovery != ""
}

// upgradeImport links the preferred source at a destination. The intent is
// saved first and every step can be repeated after an interruption.
func (f *Filer) upgradeImport(srcDir, dstRoot string, p PlanEntry) error {
	record := *p.upgrade
	deferred := func(message string) error {
		if record.Recovery != "" {
			message += "; inspect " + record.Recovery
		}
		return fmt.Errorf("%w: %s", errRepairDeferred, message)
	}
	src, srcErr := importInfo(record.Source)
	dst, dstErr := importInfo(record.Destination)
	if srcErr != nil || dstErr != nil || !insideRoot(dstRoot, record.Destination) {
		return deferred("upgrade paths changed")
	}
	if !os.SameFile(src, dst) {
		old, err := importInfo(record.Staged)
		if err != nil || !os.SameFile(old, dst) || identity(dst) != record.After {
			return deferred("existing library file changed")
		}
		if err := compareCBZ(record.Source, record.Destination, false); err != nil {
			return deferred(err.Error())
		}
		if err := keepsComicInfo(record.Source, record.Destination); err != nil {
			return deferred(err.Error())
		}
		if record.Recovery == "" {
			tmp, err := os.MkdirTemp(filepath.Dir(record.Destination), ".mangarr-upgrade-")
			if err != nil {
				return err
			}
			record.Recovery = filepath.Join(tmp, "retained")
			if err := f.Imports.TransferImport(srcDir, record); err != nil {
				_ = os.Remove(tmp)
				return fmt.Errorf("save upgrade intent: %w", err)
			}
		}
		if err := os.Link(record.Source, record.Recovery); err != nil && !os.IsExist(err) {
			return fmt.Errorf("stage upgrade: %w", err)
		}
		staged, stagedErr := importInfo(record.Recovery)
		now, nowErr := importInfo(record.Destination)
		if stagedErr != nil || nowErr != nil || identity(staged) != identity(src) || identity(now) != record.After {
			return deferred("files changed while staging")
		}
		if err := exchange(record.Recovery, record.Destination); err != nil {
			if p.previous != nil && errors.Is(err, errRepairDeferred) {
				// Unsupported here: withdraw the intent and keep the old owner.
				if restoreErr := f.Imports.TransferImport(p.previous.SourceDir, p.previous.Import); restoreErr != nil {
					return fmt.Errorf("restore import owner: %w", restoreErr)
				}
				if now, err := importInfo(record.Source); err == nil && os.SameFile(now, staged) {
					_ = os.Remove(record.Recovery) // only the extra link staged above
				}
				_ = os.Remove(filepath.Dir(record.Recovery))
			}
			return err
		}
	}
	if displaced, err := importInfo(record.Recovery); err == nil {
		old, oldErr := importInfo(record.Staged)
		if oldErr != nil || !os.SameFile(displaced, old) {
			return deferred("displaced file is the only copy")
		}
		if err := os.Remove(record.Recovery); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return deferred(err.Error())
	}
	_ = os.Remove(filepath.Dir(record.Recovery))
	record.Before, record.After = identity(src), identity(src)
	record.Recovery, record.Staged = "", ""
	if err := f.Imports.SaveImport(srcDir, dstRoot, record); err != nil {
		return fmt.Errorf("save upgraded import: %w", err)
	}
	return nil
}
