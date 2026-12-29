package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gavinmcfall/mangarr/internal/anilist"
	"github.com/gavinmcfall/mangarr/internal/classifier"
	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/poller"
	"github.com/gavinmcfall/mangarr/internal/scanner"
	"github.com/gavinmcfall/mangarr/internal/store"
	"github.com/gavinmcfall/mangarr/internal/suwayomi"
)

type migrationCategories map[string]suwayomi.CacheEntry

func (m migrationCategories) Lookup(path string) (suwayomi.CacheEntry, bool) {
	entry, ok := m[path]
	return entry, ok
}

type migrationMetadata struct{ calls int }

type migrationInbox struct{ manual, downloaded string }

func (m migrationInbox) ScanAll() ([]model.Series, error) {
	manual, err := scanner.Scan(m.manual, "manual")
	if err != nil {
		return nil, err
	}
	downloaded, err := scanner.Scan(m.downloaded, "suwayomi")
	return append(manual, downloaded...), err
}

func (m *migrationMetadata) Lookup(context.Context, string) (anilist.Result, error) {
	m.calls++
	return anilist.Result{}, fmt.Errorf("no metadata in fixture")
}

func TestSettingsSingleBindingOverrideRoundTrip(t *testing.T) {
	srv := suwayomiStubServer(t, []map[string]any{{"id": 0, "name": "Default", "order": 0}}, 0)
	defer srv.Close()

	db := filepath.Join(t.TempDir(), "mangarr.db")
	open := func() *store.Store {
		t.Helper()
		st, err := store.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	defer func() { st.Close() }()
	h := NewHandler(HandlerOpts{Store: st, Runner: &fakeRunner{}})
	save := func(form url.Values) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != http.StatusSeeOther {
			t.Fatalf("settings POST: %d %s", resp.Code, resp.Body.String())
		}
	}
	get := func(path string) string {
		t.Helper()
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, path, nil))
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: %d", path, resp.Code)
		}
		return resp.Body.String()
	}
	manual, downloaded, target := t.TempDir(), t.TempDir(), t.TempDir()
	for _, inbox := range []string{manual, downloaded} {
		// Discovery only; this fixture does not exercise archive filing.
		if err := os.WriteFile(filepath.Join(inbox, "Chapter 1.cbz"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	form := url.Values{
		"rename_scheme": {"{series}/{series} - Ch.{chapter}.cbz"}, "file_mode": {string(model.ModeHardlink)},
		"download_root": {manual, downloaded}, "suwayomi_base_url": {srv.URL},
		"binding_id_new1": {"0"}, "binding_name_new1": {"Shared comics"},
		"binding_library_root_new1": {target}, "binding_kavita_lib_new1": {"917"},
	}
	save(form)
	bindings, err := st.ListBindings()
	if err != nil || len(bindings) != 1 || bindings[0].KavitaLibID != 917 || bindings[0].ID == 917 {
		t.Fatalf("expected one local binding distinct from reader ID: %+v, %v", bindings, err)
	}
	id := bindings[0].ID
	form.Set("binding_id_new1", fmt.Sprint(id))
	form.Set("rule_id_new1", "0")
	form.Set("rule_name_new1", "Manual inbox")
	form.Set("rule_path_new1", manual)
	form.Set("rule_binding_new1", fmt.Sprint(id))
	form.Set("default_binding_id", fmt.Sprint(id))
	form.Set("override_category_0", "0")
	form.Set("override_binding_0", fmt.Sprint(id))
	save(form)

	assertRendered := func() {
		t.Helper()
		for _, path := range []string{"/settings", "/api/suwayomi/categories/fragment"} {
			body := get(path)
			for _, want := range []string{`name="override_binding_0"`, `<option value="0" selected>Default</option>`, fmt.Sprintf(`<option value="%d" selected>Shared comics</option>`, id), `+ Add override`} {
				if !strings.Contains(body, want) {
					t.Errorf("%s does not render %q", path, want)
				}
			}
			if got := strings.Count(body, `<option value="">(select category)</option>`); got != 2 {
				t.Errorf("%s: want a blank placeholder in the saved and new rows, got %d", path, got)
			}
			if strings.Contains(body, "Configure AniList Classification") || strings.Contains(body, "No rules configured.") || strings.Contains(body, "No bindings configured.") || strings.Contains(body, ">unmapped<") {
				t.Errorf("%s renders stale empty or legacy routing state", path)
			}
		}
	}
	assertRendered()
	settings, err := st.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.LibraryRoots = map[model.ContentType]string{model.TypeManga: t.TempDir()}
	settings.KavitaLibIDsByType = map[model.ContentType]int64{model.TypeManga: 42}
	settings.SuwayomiCategoryOverrides = map[int64]int64{5: 42}
	if err := st.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	h = NewHandler(HandlerOpts{Store: st, Runner: &fakeRunner{}})
	assertRendered()
	// Replay the selected fields against the reopened store as an ordinary save.
	rules, err := st.ListRules()
	if err != nil || len(rules) != 1 || rules[0].BindingID != id || rules[0].Condition.SourcePathPrefix == nil || *rules[0].Condition.SourcePathPrefix != manual {
		t.Fatalf("reopened rule changed: %+v, %v", rules, err)
	}
	form.Set("rule_id_new1", fmt.Sprint(rules[0].ID))
	save(form)
	assertRendered()
	settings, err = st.GetSettings()
	if err != nil || settings.FileMode != model.ModeHardlink || settings.DefaultBindingID == nil || *settings.DefaultBindingID != id || settings.SuwayomiCategoryBindings[0] != id || settings.SuwayomiCategoryOverrides[5] != 42 {
		t.Fatalf("reopened settings lost routing references or rollback data: %+v, %v", settings, err)
	}
	bindings, err = st.ListBindings()
	if err != nil || len(bindings) != 1 || bindings[0].ID != id || bindings[0].LibraryRoot != target || bindings[0].KavitaLibID != 917 {
		t.Fatalf("reopened binding changed: %+v, %v", bindings, err)
	}
	metadata := &migrationMetadata{}
	c := classifier.New(metadata, migrationCategories{downloaded: {CategoryIDs: []int64{0}}}, st)
	for _, tc := range []struct{ path, via string }{
		{manual, classifier.ViaPathRulePrefix}, {downloaded, classifier.ViaSuwayomiOverridePrefix},
		{t.TempDir(), classifier.ViaDefaultBinding},
	} {
		got, err := c.Classify(context.Background(), classifier.ScanItem{ParentDir: tc.path, Title: "Fixture"})
		if err != nil || got.BindingID != id || !strings.HasPrefix(got.Via, tc.via) {
			t.Errorf("classify %s: %+v, %v", tc.path, got, err)
		}
	}
	if metadata.calls != 1 {
		t.Errorf("only default fallback should consult metadata; got %d calls", metadata.calls)
	}
	previewer := &poller.Poller{Scanner: migrationInbox{manual, downloaded}, Classifier: c, Bindings: st, Store: st}
	preview, err := previewer.Preview(context.Background())
	if err != nil || len(preview) != 2 {
		t.Fatalf("expected two preview results: %+v, %v", preview, err)
	}
	for _, entry := range preview {
		if entry.Status != "matched" || entry.DstRoot != target || entry.BindingName != "Shared comics" {
			t.Errorf("unexpected preview result: %+v", entry)
		}
		want := fmt.Sprintf("%s%d", classifier.ViaPathRulePrefix, rules[0].ID)
		if entry.SourcePath == downloaded {
			want = classifier.ViaSuwayomiOverridePrefix + "0"
		}
		if entry.Reason != want {
			t.Errorf("preview reason for %s: got %q, want %q", entry.Source, entry.Reason, want)
		}
	}
	if metadata.calls != 1 {
		t.Errorf("preview for both inputs should bypass metadata; got %d total calls", metadata.calls)
	}
}
