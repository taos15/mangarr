package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/store"
)

// identityStore is implemented by *store.Store. Handlers degrade without it.
type identityStore interface {
	SeriesIdentities() ([]*store.SeriesIdentity, error)
	AddSeriesAlias(id int64, title string) error
	LinkSeries(id, other int64) error
	SeparateSeries(id, other int64) error
	PreferSeries(id int64, preferred bool) error
	SetFileChoice(series model.Series, source, choice string) error
}

// noteCandidates points Preview rows at undecided title matches.
func noteCandidates(rows []previewRow, all []*store.SeriesIdentity) {
	byPath := make(map[string]*store.SeriesIdentity, len(all))
	for _, s := range all {
		byPath[s.SourcePath] = s
	}
	for i := range rows {
		if s := byPath[rows[i].SourcePath]; s != nil {
			for _, c := range s.Candidates {
				rows[i].FileNotes = append(rows[i].FileNotes, "possible match, decide on the series page: "+c.Title+" ("+c.SourcePath+")")
			}
		}
	}
}

// apiSeriesIdentity applies one owner decision about which sources belong
// together. It changes records only; files move on a later filing pass.
func (h *Handler) apiSeriesIdentity(w http.ResponseWriter, r *http.Request) {
	h.changeIdentity(w, r, func(ids identityStore, s model.Series) error {
		other, _ := strconv.ParseInt(r.FormValue("other"), 10, 64)
		switch r.FormValue("action") {
		case "link":
			return ids.LinkSeries(s.ID, other)
		case "separate":
			return ids.SeparateSeries(s.ID, other)
		case "prefer":
			return ids.PreferSeries(s.ID, true)
		case "unprefer":
			return ids.PreferSeries(s.ID, false)
		case "alias":
			return ids.AddSeriesAlias(s.ID, r.FormValue("title"))
		}
		return store.ErrIdentity
	})
}

// apiSeriesFileChoice saves how to treat a file whose destination is taken.
func (h *Handler) apiSeriesFileChoice(w http.ResponseWriter, r *http.Request) {
	h.changeIdentity(w, r, func(ids identityStore, s model.Series) error {
		return ids.SetFileChoice(s, r.FormValue("source"), r.FormValue("choice"))
	})
}

func (h *Handler) changeIdentity(w http.ResponseWriter, r *http.Request, apply func(identityStore, model.Series) error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "invalid id", http.StatusBadRequest)
		return
	}
	ids, ok := h.store.(identityStore)
	if !ok {
		http.Error(w, "series identities not available", http.StatusServiceUnavailable)
		return
	}
	if h.lockFiling != nil {
		defer h.lockFiling()()
	}
	s, err := h.store.GetSeriesByID(id)
	if err != nil {
		http.Error(w, "series not found", http.StatusNotFound)
		return
	}
	if err := apply(ids, s); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrIdentity) {
			status = http.StatusBadRequest
		}
		http.Error(w, err.Error(), status)
		return
	}
	http.Redirect(w, r, "/series/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}
