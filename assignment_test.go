package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gavinmcfall/mangarr/internal/classifier"
	"github.com/gavinmcfall/mangarr/internal/config"
	"github.com/gavinmcfall/mangarr/internal/filer"
	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/poller"
	"github.com/gavinmcfall/mangarr/internal/store"
	"github.com/gavinmcfall/mangarr/internal/web"
)

func TestUnmatchedAssignmentUsesSavedBinding(t *testing.T) {
	db := filepath.Join(t.TempDir(), "mangarr.db")
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	source, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "Chapter 1.cbz"), []byte("disposable chapter"), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := st.UpsertSeries(model.Series{Title: "Fixture", SourcePath: source, Status: model.StatusUnmatched})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveBindings([]model.Binding{{Name: "Shared comics", LibraryRoot: root}}); err != nil {
		t.Fatal(err)
	}
	bindings, err := st.ListBindings()
	if err != nil || len(bindings) != 1 {
		t.Fatalf("load fixture binding: %+v, %v", bindings, err)
	}
	p := &poller.Poller{Store: st, Bindings: st, Assignments: st, Filer: &filerAdapter{inner: &filer.Filer{Mode: model.ModeHardlink, Scheme: "{series}/{series} - Ch.{chapter}.cbz"}, settings: st}, Activity: st}
	h := newWebHandler(config.Config{}, web.HandlerOpts{Store: st, SeriesFiler: p})
	post := func(form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/series/%d/assign", id), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		return res
	}
	legacy := post(url.Values{"type": {"Manga"}})
	rows, err := st.ListUnmatched()
	if legacy.Code < 400 || err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Type != model.TypeUnknown {
		t.Errorf("failed assignment must stay actionable without changing type: status %d, body %q, rows %+v, %v", legacy.Code, legacy.Body.String(), rows, err)
	}
	res := post(url.Values{"binding_id": {fmt.Sprint(bindings[0].ID)}})
	if res.Code != http.StatusOK || res.Body.Len() != 0 {
		t.Fatalf("binding assignment: HTTP %d %q", res.Code, res.Body.String())
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	st = reopened
	assertAssignment(t, st, id, bindings[0].ID, model.StatusFiled)
	// Preview hydrates the override from the reopened store, rather than
	// supplying the expected binding ID directly to the classifier.
	p.Store, p.Bindings, p.Assignments, p.Activity = st, st, st, st
	p.Filer.(*filerAdapter).settings = st
	p.Classifier = classifier.New(nil, nil, st)
	preview, err := p.PreviewOne(context.Background(), id)
	if err != nil || preview.Status != "matched" || preview.DstRoot != root || preview.Reason != classifier.ViaManual {
		t.Fatalf("reopened Preview did not honor the manual binding: %+v, %v", preview, err)
	}
	row, err := st.GetSeriesByID(id)
	if err != nil {
		t.Fatal(err)
	}
	// Only a rescan that really files can place a new chapter.
	if err := os.WriteFile(filepath.Join(source, "Chapter 2.cbz"), []byte("second chapter"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.Scanner, p.Unmatched = assignmentScanner{row}, st
	if err := p.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "Fixture", "Fixture - Ch.2.cbz")); err != nil {
		t.Fatalf("rescan did not file through the reopened store: %v", err)
	}
	assertAssignment(t, st, id, bindings[0].ID, model.StatusFiled)
}

func assertAssignment(t *testing.T, st *store.Store, seriesID, bindingID int64, status model.Status) {
	t.Helper()
	s, err := st.GetSeriesByID(seriesID)
	if err != nil || s.Status != status || s.Type != model.TypeUnknown {
		t.Fatalf("unexpected series state: %+v, %v", s, err)
	}
	if bindingID == 0 {
		if s.ManualBindingID != nil || s.CurrentBindingID != nil {
			t.Fatalf("failed assignment changed binding fields: %+v", s)
		}
	} else if s.ManualBindingID == nil || *s.ManualBindingID != bindingID || s.CurrentBindingID == nil || *s.CurrentBindingID != bindingID {
		t.Fatalf("expected both binding fields = %d, got %+v", bindingID, s)
	}
	list, err := st.ListUnmatched()
	if err != nil || (status == model.StatusUnmatched && (len(list) != 1 || list[0].ID != seriesID)) || (status != model.StatusUnmatched && len(list) != 0) {
		t.Fatalf("unexpected Unmatched result for %s: %+v, %v", status, list, err)
	}
}

type assignmentScan struct {
	st         *store.Store
	seriesID   int64
	seen       []int64
	beforeSave bool
}

func (s *assignmentScan) ScanLibrary(id int64) error {
	s.seen = append(s.seen, id)
	row, err := s.st.GetSeriesByID(s.seriesID)
	s.beforeSave = err != nil || row.ManualBindingID == nil || row.CurrentBindingID == nil || row.Status == model.StatusUnmatched
	return errors.New("disposable reader failure")
}

func TestUnmatchedAssignmentOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name       string
		mode       model.FileMode
		httpStatus int
		status     model.Status
	}{
		{"reader failure after saved hardlink", model.ModeHardlink, 200, model.StatusFiled},
		{"partial conflict", model.ModeHardlink, 200, model.StatusConflict},
		{"move conflict survives subsequent skip", model.ModeMove, 200, model.StatusConflict},
		{"placement failure", model.ModeHardlink, 500, model.StatusUnmatched},
		{"save failure after move", model.ModeMove, 500, model.StatusUnmatched},
		{"partial move failure", model.ModeMove, 500, model.StatusUnmatched},
		{"binding changed before save", model.ModeHardlink, 500, model.StatusUnmatched},
		{"removed binding", model.ModeHardlink, 409, model.StatusUnmatched},
		{"unconfigured binding", model.ModeHardlink, 409, model.StatusUnmatched},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "mangarr.db")
			st, err := store.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { st.Close() }()
			source, root, other, legacy := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
			src := filepath.Join(source, "Chapter 1.cbz")
			if err := os.WriteFile(src, []byte("chapter one"), 0o600); err != nil {
				t.Fatal(err)
			}
			id, err := st.UpsertSeries(model.Series{Title: "Fixture", SourcePath: source, Status: model.StatusUnmatched})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SaveSettings(model.Settings{FileMode: tc.mode, LibraryRoots: map[model.ContentType]string{model.TypeManga: legacy}, KavitaLibIDsByType: map[model.ContentType]int64{model.TypeManga: 999}}); err != nil {
				t.Fatal(err)
			}
			chosen := model.Binding{ID: 12, Name: "Chosen", LibraryRoot: root, KavitaLibID: 917}
			unselected := model.Binding{ID: 7, Name: "Other", LibraryRoot: other, KavitaLibID: 731}
			bindings := []model.Binding{unselected, chosen}
			if tc.name == "unconfigured binding" {
				bindings[1].LibraryRoot = ""
			}
			if err := st.SaveBindings(bindings); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(root, "Fixture", "Fixture - Ch.1.cbz")
			switch tc.name {
			case "move conflict survives subsequent skip":
				if err := os.WriteFile(filepath.Join(source, "Chapter 1 extra.cbz"), []byte("same number"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "partial conflict":
				if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dst, []byte("pre-existing"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(source, "Chapter 2.cbz"), []byte("chapter two"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "placement failure":
				if err := os.WriteFile(filepath.Dir(dst), []byte("blocks directory creation"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "save failure after move":
				if _, err := st.DB().Exec(`CREATE TRIGGER reject_assignment BEFORE UPDATE OF manual_binding_id ON series BEGIN SELECT RAISE(ABORT, 'fixture save blocked'); END`); err != nil {
					t.Fatal(err)
				}
			}
			scanner := &assignmentScan{st: st, seriesID: id}
			p := &poller.Poller{Store: st, Bindings: st, Assignments: st, Activity: st, Kavita: scanner,
				Filer: &filerAdapter{inner: &filer.Filer{Scheme: "{series}/{series} - Ch.{chapter}.cbz"}, settings: st}}
			if tc.name == "binding changed before save" {
				p.Assignments = assignmentWriterFunc{Store: st, save: func(id int64, binding model.Binding, status model.Status) error {
					changed := chosen
					changed.LibraryRoot = other
					if err := st.SaveBindings([]model.Binding{unselected, changed}); err != nil {
						t.Fatal(err)
					}
					return st.SaveSeriesAssignment(id, binding, status)
				}}
			}
			if tc.name == "partial move failure" {
				if err := os.WriteFile(filepath.Join(source, "Chapter 2.cbz"), []byte("chapter two"), 0o600); err != nil {
					t.Fatal(err)
				}
				p.Filer = assignmentFilerFunc(func(_ model.Series, root string) error {
					if root != chosen.LibraryRoot {
						t.Fatal("interrupted assignment attempted to use another binding")
					}
					if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Rename(src, dst); err != nil {
						t.Fatal(err)
					}
					return errors.New("fixture failure after the first move")
				})
			}
			h := newWebHandler(config.Config{}, web.HandlerOpts{Store: st, SeriesFiler: p})
			get := func(handler http.Handler, path string) string {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
				if rec.Code != 200 {
					t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
				}
				return rec.Body.String()
			}
			before := get(h, "/unmatched")
			if !strings.Contains(before, `<option value="7">Other</option>`) || (strings.Contains(before, `<option value="12">Chosen</option>`) != (tc.name != "unconfigured binding")) {
				t.Fatalf("page did not render local binding options")
			}
			if tc.name == "removed binding" {
				if err := st.SaveBindings([]model.Binding{unselected}); err != nil {
					t.Fatal(err)
				}
			}
			postForm := func(form string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/series/%d/assign", id), strings.NewReader(form))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				res := httptest.NewRecorder()
				h.ServeHTTP(res, req)
				return res
			}
			post := func() *httptest.ResponseRecorder { return postForm("binding_id=12") }
			res := post()
			if res.Code != tc.httpStatus || (tc.httpStatus == 200 && res.Body.Len() != 0) {
				t.Fatalf("unexpected assignment response: %d %s", res.Code, res.Body.String())
			}
			var wantBinding int64
			if tc.status != model.StatusUnmatched {
				wantBinding = chosen.ID
				if len(scanner.seen) != 1 || scanner.seen[0] != chosen.KavitaLibID || scanner.beforeSave {
					t.Fatalf("reader must scan only selected external ID after save: %+v", scanner)
				}
			} else if len(scanner.seen) != 0 {
				t.Fatalf("failed assignment requested scans: %v", scanner.seen)
			}
			assertAssignment(t, st, id, wantBinding, tc.status)
			entries, err := st.ListActivity(10)
			if err != nil {
				t.Fatal(err)
			}
			var recovery, conflict, readerError bool
			for _, entry := range entries {
				recovery = recovery || entry.Action == model.ActionError && strings.Contains(entry.Detail, root) && strings.Contains(entry.Detail, "inspect both paths")
				conflict = conflict || entry.Action == model.ActionConflict
				readerError = readerError || entry.Action == model.ActionError && strings.Contains(entry.Detail, "kavita scan library 917")
			}
			switch tc.name {
			case "move conflict survives subsequent skip":
				p.Scanner, p.Unmatched, p.Classifier = assignmentScanner{{Title: "Fixture", SourcePath: source}}, st, classifier.New(nil, nil, st)
				if err := p.RunOnce(context.Background()); err != nil {
					t.Fatal(err)
				}
				assertAssignment(t, st, id, chosen.ID, model.StatusConflict)
				remaining, err := os.ReadDir(source)
				if err != nil || len(remaining) != 1 || !conflict {
					t.Fatalf("same-name move collision was lost: %v, %v", remaining, err)
				}
			case "reader failure after saved hardlink":
				a, aErr := os.Stat(src)
				b, bErr := os.Stat(dst)
				if aErr != nil || bErr != nil || !os.SameFile(a, b) || !readerError {
					t.Fatal("expected real hardlink and recorded, nonfatal scan failure")
				}
				if again := post(); again.Code != http.StatusConflict || len(scanner.seen) != 1 {
					t.Fatal("repeated assignment must reject a series already assigned")
				}
			case "partial conflict":
				a, aErr := os.ReadFile(dst)
				b, bErr := os.ReadFile(filepath.Join(filepath.Dir(dst), "Fixture - Ch.2.cbz"))
				if aErr != nil || bErr != nil || string(a) != "pre-existing" || string(b) != "chapter two" || !conflict {
					t.Fatalf("partial filing damaged existing data or failed to file the other chapter: %q, %q, %v, %v", a, b, aErr, bErr)
				}
			case "save failure after move", "binding changed before save":
				data, err := os.ReadFile(dst)
				if err != nil || string(data) != "chapter one" || !strings.Contains(res.Body.String(), "files may already be placed") || !recovery {
					t.Fatalf("save failure must retain destination file and explain recovery: %q, %v, %q", data, err, res.Body.String())
				}
			case "partial move failure":
				if b, err := os.ReadFile(dst); err != nil || string(b) != "chapter one" {
					t.Fatalf("first moved chapter was not retained: %q, %v", b, err)
				}
				if r := postForm("binding_id=7&confirm_recovery=true"); r.Code != http.StatusConflict || !strings.Contains(r.Body.String(), "same destination") {
					t.Fatalf("must prevent splitting a partial move across roots: %d %s", r.Code, r.Body.String())
				}
				req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/series/%d/reclassify", id), strings.NewReader("binding_id=7"))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				blocked := httptest.NewRecorder()
				h.ServeHTTP(blocked, req)
				if blocked.Code != http.StatusConflict {
					t.Fatalf("reclassify must not acknowledge a competing override during recovery: %d %s", blocked.Code, blocked.Body.String())
				}
			}
			if tc.name == "save failure after move" {
				if _, err := os.Stat(src); !os.IsNotExist(err) {
					t.Fatalf("move did not preserve its semantics: %v", err)
				}
				if _, err := st.DB().Exec(`DROP TRIGGER reject_assignment`); err != nil {
					t.Fatal(err)
				}
				if again := post(); again.Code != http.StatusConflict || len(scanner.seen) != 0 {
					t.Fatal("unconfirmed retry must not proceed")
				}
				if again := postForm("binding_id=12&confirm_recovery=true"); again.Code != http.StatusInternalServerError || len(scanner.seen) != 0 {
					t.Fatal("empty source retry must not be recorded as a new successful assignment")
				}
			}
			if tc.name == "placement failure" || tc.name == "removed binding" || tc.name == "unconfigured binding" {
				if _, err := os.ReadFile(dst); err == nil {
					t.Fatal("failed assignment unexpectedly created destination")
				}
			}
			if tc.name == "placement failure" && (!strings.Contains(res.Body.String(), "inspect source and destination") || !recovery) {
				t.Fatal("placement failure did not surface recovery instructions")
			}
			for _, path := range []string{legacy, other} {
				if files, err := os.ReadDir(path); err != nil || len(files) != 0 {
					t.Fatalf("unselected path was touched: %q, %v", path, err)
				}
			}
			if _, found, err := st.GetCachedClassification("Fixture"); err != nil || found {
				t.Fatalf("assignment must not write title cache: %v, %v", found, err)
			}
			if err := st.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := store.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			st = reopened
			assertAssignment(t, st, id, wantBinding, tc.status)
			fresh := newWebHandler(config.Config{}, web.HandlerOpts{Store: st})
			body := get(fresh, "/unmatched")
			if strings.Contains(body, fmt.Sprintf(`id="unmatched-%d"`, id)) != (tc.status == model.StatusUnmatched) {
				t.Fatalf("reloaded page does not match persisted assignment outcome")
			}
			if tc.name == "partial move failure" || tc.name == "save failure after move" {
				if !strings.Contains(body, `name="confirm_recovery"`) || !strings.Contains(body, root) {
					t.Fatal("recovery destination and confirmation must survive restart")
				}
				beforePastGrace := time.Now().Add(-time.Hour)
				if err := st.SetSeriesMissingSince(id, &beforePastGrace); err != nil {
					t.Fatal(err)
				}
				p.Store, p.Bindings, p.Unmatched, p.Activity, p.Settings = st, st, st, st, st
				p.Classifier = unmatchedAssignmentClassifier{}
				p.Scanner = assignmentScanner{{Title: "Other sample", SourcePath: t.TempDir()}}
				if tc.name == "partial move failure" {
					p.Scanner = assignmentScanner{{Title: "Fixture", SourcePath: source}}
				}
				p.Filer = assignmentFilerFunc(func(model.Series, string) error { t.Fatal("scan bypassed assignment recovery"); return nil })
				if err := p.RunOnce(context.Background()); err != nil {
					t.Fatal(err)
				}
				row, err := st.GetSeriesByID(id)
				if err != nil || row.Status != model.StatusUnmatched || row.AssignmentRecoveryRoot != root {
					t.Fatalf("normal scan must not hide or reroute a recovery row: %+v, %v", row, err)
				}
				if tc.name == "partial move failure" {
					if err := os.Rename(dst, src); err != nil {
						t.Fatal(err)
					}
					p.Assignments, p.Kavita = st, nil
					p.Filer = &filerAdapter{inner: &filer.Filer{Scheme: "{series}/{series} - Ch.{chapter}.cbz"}, settings: st}
					if r := postForm("binding_id=12&confirm_recovery=true"); r.Code != http.StatusOK {
						t.Fatalf("reconciled same-root retry: %d %s", r.Code, r.Body.String())
					}
					row, err := st.GetSeriesByID(id)
					if err != nil || row.AssignmentRecoveryRoot != "" {
						t.Fatalf("successful retry must clear recovery: %+v, %v", row, err)
					}
					assertAssignment(t, st, id, chosen.ID, model.StatusFiled)
				}
			}
		})
	}
}

type assignmentScanner []model.Series

func (s assignmentScanner) ScanAll() ([]model.Series, error) { return s, nil }

type unmatchedAssignmentClassifier struct{}

func (unmatchedAssignmentClassifier) Classify(context.Context, classifier.ScanItem) (model.Decision, error) {
	return model.Decision{Via: classifier.ViaUnmatched}, nil
}

type assignmentFilerFunc func(model.Series, string) error

func (fn assignmentFilerFunc) File(s model.Series, root string) ([]filer.PlanEntry, error) {
	return nil, fn(s, root)
}

type assignmentWriterFunc struct {
	*store.Store
	save func(int64, model.Binding, model.Status) error
}

func (fn assignmentWriterFunc) SaveSeriesAssignment(id int64, binding model.Binding, status model.Status) error {
	return fn.save(id, binding, status)
}
