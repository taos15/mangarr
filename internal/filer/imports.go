package filer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gavinmcfall/mangarr/internal/model"
)

var errRepairDeferred = errors.New("hardlink repair deferred")

// Import records an actual placement, never an inferred legacy match.
type Import struct {
	Source, Destination string
	Title               string
	Mode                model.FileMode
	Before, After       string // source and destination identity at placement
	Recovery            string // durable intent; points to the retained exchange path
	Staged              string // identity of the proposed enriched archive
}

type ImportStore interface {
	ListImports(sourceDir, libraryRoot string) ([]Import, error)
	SaveImport(sourceDir, libraryRoot string, file Import) error
	ImportOwner(destination, sourceDir string) (*Owner, error)
	TransferImport(sourceDir string, file Import) error
	AdoptImport(sourceDir string, file Import) error
	PlacementTitle(sourceDir, libraryRoot string) (string, error)
	ListReviews(sourceDir string) (map[string]Review, error)
	SaveComparison(source string, review Review) error
	MarkLibraryChanged(path string) error
}

func importInfo(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("not a regular file: %s", path)
	}
	return info, err
}

func identity(info os.FileInfo) string {
	id := fileID(info)
	if id == "" {
		return "" // unverifiable across restart on this platform
	}
	return fmt.Sprintf("%s:%d:%d", id, info.Size(), info.ModTime().UnixNano())
}

// Settled reports whether the destination is still the recorded file and no
// repair or upgrade is pending. An unverifiable identity is not settled.
func (record Import) Settled() bool {
	info, err := importInfo(record.Destination)
	return err == nil && record.Recovery == "" && record.After != "" && identity(info) == record.After
}

// inspectImport does not mutate either path. Only a library-side replacement
// of a managed link, with an unchanged source and equivalent pages, is repairable.
func inspectImport(p *PlanEntry, record Import, src, dst os.FileInfo) {
	p.Mode = record.Mode
	p.Action = PlanConflict
	p.claimedBy = p.DstPath
	p.Error = "managed file changed or is missing; neither path was modified"
	if src == nil || dst == nil {
		if record.Recovery != "" {
			p.Error += "; retained file: " + record.Recovery
		}
		return
	}
	if record.Recovery != "" {
		p.Error = "interrupted or competing repair; retained file: " + record.Recovery
		if !canExchange {
			return
		}
		if os.SameFile(src, dst) && identity(src) == record.Staged {
			if old, err := importInfo(record.Recovery); os.IsNotExist(err) || err == nil && identity(old) == record.Before {
				planRepair(p, record, "finalize interrupted hardlink repair")
			}
		} else if identity(src) == record.Before && identity(dst) == record.Staged {
			if staged, err := importInfo(record.Recovery); os.IsNotExist(err) || err == nil && os.SameFile(staged, dst) {
				planRepair(p, record, "resume interrupted hardlink repair")
			}
		}
		return
	}
	if record.Mode == model.ModeHardlink && os.SameFile(src, dst) {
		p.Action, p.Error = PlanSkip, ""
		return
	}
	if (record.Mode == model.ModeCopy || record.Mode == model.ModeMove) && record.Before != "" && record.After != "" &&
		identity(src) == record.Before && identity(dst) == record.After {
		p.Action, p.Error, p.Note = PlanSkip, "", "managed "+string(record.Mode)
		return
	}
	if record.Mode != model.ModeHardlink || record.Before == "" || identity(src) != record.Before ||
		!sameDevice(src, dst) || !sameAccess(src, dst) || sameOriginalInode(record.After, dst) {
		return
	}
	if err := compareCBZ(p.SrcPath, p.DstPath, true); err != nil {
		p.Error = err.Error()
		return
	}
	if !canExchange {
		p.Error = "metadata-only library replacement; atomic exchange unavailable on this platform"
		return
	}
	record.Staged = identity(dst)
	planRepair(p, record, "metadata-only library replacement")
}

func planRepair(p *PlanEntry, record Import, note string) {
	p.Action, p.Error, p.Note = PlanRepair, "", note
	p.repair = &record
}

func sameOriginalInode(saved string, now os.FileInfo) bool {
	id := fileID(now)
	return id != "" && strings.HasPrefix(saved, id+":")
}

// Persist the intent before exchange so a restart can distinguish a staged
// replacement from a displaced original, including after successful unlink.
func (f *Filer) repairImport(srcDir, dstRoot string, p PlanEntry) error {
	record := *p.repair
	src, srcErr := importInfo(p.SrcPath)
	dst, dstErr := importInfo(p.DstPath)
	if srcErr != nil || dstErr != nil || !insideRoot(dstRoot, p.DstPath) || !sameAccess(src, dst) || identity(dst) != record.Staged {
		return fmt.Errorf("repair paths changed before staging")
	}
	if record.Recovery != "" && os.SameFile(src, dst) {
		return f.finalizeRepair(srcDir, dstRoot, record)
	}
	if identity(src) != record.Before {
		return fmt.Errorf("source changed before staging")
	}
	if record.Recovery == "" {
		tmp, err := os.MkdirTemp(srcDir, ".mangarr-repair-")
		if err != nil {
			return err
		}
		record.Recovery = filepath.Join(tmp, "retained")
		if err := f.Imports.SaveImport(srcDir, dstRoot, record); err != nil {
			return fmt.Errorf("save repair intent at %s: %w", record.Recovery, err)
		}
	}
	if !insideRoot(srcDir, record.Recovery) {
		return fmt.Errorf("repair staging directory escapes source directory")
	}
	if err := os.Link(p.DstPath, record.Recovery); err != nil && !os.IsExist(err) {
		return fmt.Errorf("stage repair: %w", err)
	}
	staged, stagedErr := importInfo(record.Recovery)
	if stagedErr != nil || identity(staged) != record.Staged {
		return fmt.Errorf("library changed while staging; retained: %s", record.Recovery)
	}
	if current, err := importInfo(p.SrcPath); err != nil || identity(current) != record.Before || !sameAccess(current, staged) {
		return fmt.Errorf("source changed before exchange; staged file retained at %s", record.Recovery)
	}
	if current, err := importInfo(record.Recovery); err != nil || !os.SameFile(current, staged) || identity(current) != record.Staged {
		return fmt.Errorf("staging changed before exchange; inspect %s", record.Recovery)
	}
	if current, err := importInfo(p.DstPath); err != nil || !insideRoot(dstRoot, p.DstPath) || !os.SameFile(current, staged) || identity(current) != record.Staged {
		return fmt.Errorf("library changed before exchange; staged file retained at %s", record.Recovery)
	}
	if err := exchange(p.SrcPath, record.Recovery); err != nil {
		return fmt.Errorf("exchange failed; paths left intact, inspect %s: %w", record.Recovery, err)
	}
	return f.finalizeRepair(srcDir, dstRoot, record)
}

func (f *Filer) finalizeRepair(srcDir, dstRoot string, record Import) error {
	if !insideRoot(srcDir, record.Recovery) || !insideRoot(dstRoot, record.Destination) {
		return fmt.Errorf("repair path changed; inspect %s", record.Recovery)
	}
	// The staging directory is private to this repair. The read lease also
	// protects against writers that opened the original at its public path.
	if err := reclaimDisplaced(record); err != nil {
		return fmt.Errorf("cannot finalize repair; inspect %s: %w", record.Recovery, err)
	}
	dir := filepath.Dir(record.Recovery)
	record.Before, record.After = record.Staged, record.Staged
	record.Recovery, record.Staged = "", ""
	if err := f.Imports.SaveImport(srcDir, dstRoot, record); err != nil {
		return fmt.Errorf("save finalized repair: %w", err)
	}
	_ = os.Remove(dir) // best effort; never remove unexpected contents
	return nil
}

func reclaimDisplaced(record Import) error {
	old, err := leaseDisplaced(record.Recovery)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if old != nil {
		defer old.Close()
	}
	src, srcErr := importInfo(record.Source)
	dst, dstErr := importInfo(record.Destination)
	if srcErr != nil || dstErr != nil || !os.SameFile(src, dst) || identity(src) != record.Staged || identity(dst) != record.Staged {
		return fmt.Errorf("active paths no longer share the verified archive")
	}
	path, pathErr := importInfo(record.Recovery)
	if old == nil && os.IsNotExist(pathErr) {
		return nil // a previous attempt already reclaimed it
	}
	if old == nil || pathErr != nil {
		return fmt.Errorf("recovery path changed")
	}
	info, err := old.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, path) || identity(info) != record.Before || !sameAccess(info, src) {
		return fmt.Errorf("displaced file changed")
	}
	if err := checkLease(old); err != nil {
		return err
	}
	return os.Remove(record.Recovery)
}

// Validate ancestors as well as the leaf before a recorded path is reused.
// A configured root itself may be a symlink; its descendants may not escape it.
func insideRoot(root, path string) bool {
	r, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	p, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(r, p)
	return err == nil && filepath.IsLocal(rel)
}
