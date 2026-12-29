package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gavinmcfall/mangarr/internal/config"
	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/store"
	"github.com/gavinmcfall/mangarr/internal/web"
)

func TestConfiguredBrowseRootsReachProductionHandler(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "mount")
	nested := filepath.Join(root, "library & ' #")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(base, "other-mount")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(base, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANGARR_BROWSE_ROOTS", " "+root+"// , , "+other+" ")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(base, "mangarr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.SaveSettings(model.Settings{DownloadRoots: []string{nested}}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveBindings([]model.Binding{{Name: "Library", LibraryRoot: nested}}); err != nil {
		t.Fatal(err)
	}
	h := newWebHandler(cfg, web.HandlerOpts{Store: st})
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	var roots struct{ Entries []struct{ Path string } }
	res := get("/api/browse")
	if err := json.Unmarshal(res.Body.Bytes(), &roots); res.Code != http.StatusOK || err != nil {
		t.Fatalf("listing roots: %d, %v", res.Code, err)
	}
	var paths []string
	for _, entry := range roots.Entries {
		paths = append(paths, entry.Path)
	}
	if !slices.Equal(paths, []string{root, other}) {
		t.Errorf("production browser roots = %v, want %v", paths, []string{root, other})
	}
	settings := get("/settings")
	if settings.Code != http.StatusOK || !strings.Contains(settings.Body.String(), `data-browse-start=""`) || strings.Contains(settings.Body.String(), `value || "/media"`) {
		t.Error("overridden settings must open blank picker inputs at the root list, not /media")
	}
	for _, want := range []string{
		`js:{...browsePickerValues("download_root_0")}`, `js:{...browsePickerValues("download_root_' + idx + '")}`,
		`js:{...browsePickerValues("binding_library_root_1")}`, `js:{...browsePickerValues("binding_library_root___NEW_IDX__")}`,
		`replaceAll('__NEW_IDX__', idx)`, `.value || document.getElementById('browse-modal').dataset.browseStart`,
		`document.getElementById(button.dataset.browseTarget)`, `input.value = button.dataset.browsePath`,
	} {
		if !strings.Contains(settings.Body.String(), want) {
			t.Errorf("settings lacks picker wiring %q", want)
		}
	}
	for _, endpoint := range []string{"/api/browse", "/api/browse/fragment"} {
		res := get(endpoint + "?target=download_root_0&path=" + url.QueryEscape(nested))
		if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "outside the allowed") {
			t.Errorf("%s rejected configured nested path: %d %s", endpoint, res.Code, res.Body.String())
		}
	}
	for _, target := range []string{"download_root_0", "download_root_1", "binding_library_root_1", "binding_library_root_new1"} {
		fragment := "/api/browse/fragment?target=" + target
		rootPage := get(fragment + "&path=" + url.QueryEscape(root)).Body.String()
		if !strings.Contains(rootPage, `hx-get="/api/browse/fragment?path=`+url.QueryEscape(nested)+`&amp;target=`+target+`"`) {
			t.Errorf("root page lacks encoded navigation to nested directory for %s", target)
		}
		if !strings.Contains(rootPage, `hx-get="`+fragment+`"`) {
			t.Errorf("root page lacks return link for %s", target)
		}
		rootList := get(fragment).Body.String()
		if !strings.Contains(rootList, `path=`+url.QueryEscape(other)+`&amp;target=`+target) {
			t.Errorf("root list lacks navigation to second root for %s", target)
		}
		selection := get(fragment + "&path=" + url.QueryEscape(nested)).Body.String()
		if !strings.Contains(selection, `data-browse-target="`+target+`"`) || !strings.Contains(selection, `onclick="selectBrowseFolder(this)"`) || !strings.Contains(selection, `data-browse-path="`) {
			t.Errorf("select action not wired for %s", target)
		}
	}
	for _, outside := range []string{base, root + "-sibling", filepath.Join(root, "escape")} {
		query := "?target=download_root_0&path=" + url.QueryEscape(outside)
		if res := get("/api/browse" + query); res.Code != http.StatusForbidden {
			t.Errorf("outside path %q: JSON status %d", outside, res.Code)
		}
		if res := get("/api/browse/fragment" + query); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "outside the allowed") || strings.Contains(res.Body.String(), "Select this folder") {
			t.Errorf("outside path %q: unexpected fragment %s", outside, res.Body.String())
		}
	}
	for _, raw := range []string{"unset", "", " \t "} {
		if raw == "unset" {
			if err := os.Unsetenv("MANGARR_BROWSE_ROOTS"); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Setenv("MANGARR_BROWSE_ROOTS", raw)
		}
		cfg, err := config.Load()
		if err != nil {
			t.Fatal(err)
		}
		h = newWebHandler(cfg, web.HandlerOpts{Store: st})
		defaults := get("/api/browse").Body.String()
		if !strings.Contains(defaults, `"path":"/media"`) || !strings.Contains(defaults, `"path":"/config"`) || !strings.Contains(get("/settings").Body.String(), `data-browse-start="/media"`) {
			t.Errorf("blank setting %q did not preserve default roots and picker start", raw)
		}
	}
}
