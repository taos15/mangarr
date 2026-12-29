package poller

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gavinmcfall/mangarr/internal/model"
)

// Komga triggers a library scan by library ID.
type Komga interface {
	ScanLibrary(libraryID string) error
}

// RefreshStore keeps library changes until each reader has accepted a scan.
type RefreshStore interface {
	PendingRefreshes() (map[string][]string, error)
	FinishRefresh(reader, path string) error
}

// refreshReaders asks each configured reader to scan the bound libraries with
// changes it has not been told about, once per library. A failure stays pending
// for the next pass and affects neither the other reader nor the filed chapters.
// A nonempty onlyRoot limits this to one destination. Without a RefreshStore,
// every root in filed counts as changed.
func (p *Poller) refreshReaders(title, via string, bindings map[int64]model.Binding, onlyRoot string, filed []string) {
	pending := map[string][]string{"kavita": filed, "komga": filed}
	if p.Refreshes != nil {
		var err error
		if pending, err = p.Refreshes.PendingRefreshes(); err != nil {
			p.recordActivityVia(title, model.ActionError, via, fmt.Sprintf("load pending reader scans: %v", err))
			return
		}
	}
	if p.Kavita != nil {
		p.refreshReader("kavita", title, via, bindings, onlyRoot, pending["kavita"], func(b model.Binding) string {
			if b.KavitaLibID <= 0 {
				return ""
			}
			return strconv.FormatInt(b.KavitaLibID, 10)
		}, func(id string) error {
			n, err := strconv.ParseInt(id, 10, 64)
			if err == nil {
				err = p.Kavita.ScanLibrary(n)
			}
			if p.Metrics != nil {
				result := "success"
				if err != nil {
					result = "error"
				}
				p.Metrics.IncKavitaScan(result)
			}
			return err
		})
	}
	if p.Komga != nil {
		p.refreshReader("komga", title, via, bindings, onlyRoot, pending["komga"],
			func(b model.Binding) string { return b.KomgaLibID }, p.Komga.ScanLibrary)
	}
}

func (p *Poller) refreshReader(reader, title, via string, bindings map[int64]model.Binding, onlyRoot string,
	paths []string, libraryID func(model.Binding) string, scan func(string) error) {
	results := map[string]error{} // by library ID, so each is requested once
	for _, path := range paths {
		root := bindingRoot(bindings, path)
		if root == "" || onlyRoot != "" && root != filepath.Clean(onlyRoot) {
			continue
		}
		told, failed := false, false
		for _, b := range bindings {
			id := libraryID(b)
			if id == "" || b.LibraryRoot == "" || filepath.Clean(b.LibraryRoot) != root {
				continue
			}
			err, done := results[id]
			if !done {
				err = scan(id)
				results[id] = err
				if err != nil {
					p.recordActivityVia(title, model.ActionError, via, fmt.Sprintf("%s scan library %s: %v; retried on the next scan", reader, id, err))
				} else {
					p.recordActivityVia(title, model.ActionScanTriggered, via, fmt.Sprintf("%s library %s", reader, id))
				}
			}
			told, failed = true, failed || err != nil
		}
		if told && !failed && p.Refreshes != nil {
			if err := p.Refreshes.FinishRefresh(reader, path); err != nil {
				p.recordActivityVia(title, model.ActionError, via, fmt.Sprintf("save %s scan result: %v", reader, err))
			}
		}
	}
}

// bindingRoot returns the most specific binding root containing path, or "".
func bindingRoot(bindings map[int64]model.Binding, path string) string {
	best := ""
	for _, b := range bindings {
		if b.LibraryRoot == "" {
			continue
		}
		root := filepath.Clean(b.LibraryRoot)
		prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
		if len(root) > len(best) && (filepath.Clean(path) == root || strings.HasPrefix(filepath.Clean(path), prefix)) {
			best = root
		}
	}
	return best
}
