package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/store"
)

type diskBindingStore struct {
	fakeStore
	reads int
	err   error
}

func (s *diskBindingStore) ListBindings() ([]model.Binding, error) {
	s.reads++
	return s.bindings, s.err
}

func settingsDiskSection(body string) string {
	_, section, ok := strings.Cut(body, `<p class="settings-card-title">Disk Space</p>`)
	if !ok {
		return ""
	}
	section, _, _ = strings.Cut(section, `id="browse-modal"`)
	return section
}

func TestSettingsDiskShowsSavedBindingOnly(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "mangarr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root := t.TempDir()
	if err := st.SaveBindings([]model.Binding{{Name: "Shared comics", LibraryRoot: root}}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(HandlerOpts{Store: st, Runner: &fakeRunner{}})
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/settings", nil))
	disk := settingsDiskSection(res.Body.String())
	if res.Code != http.StatusOK || !strings.Contains(disk, `class="disk-row"`) || !strings.Contains(disk, "Shared comics") || !strings.Contains(disk, root) {
		t.Fatalf("expected saved binding in Settings disk section, got HTTP %d: %q", res.Code, disk)
	}
}

func TestSettingsDiskReflectsCurrentBindings(t *testing.T) {
	dir := t.TempDir()
	download, saved, legacy := dir+"/.", t.TempDir(), t.TempDir()
	st := &diskBindingStore{fakeStore: fakeStore{
		settings: model.Settings{
			DownloadRoots: []string{download},
			LibraryRoots:  map[model.ContentType]string{model.TypeManga: legacy},
		},
		bindings: []model.Binding{{ID: 1, Name: "Saved comics", LibraryRoot: saved}},
	}}
	h := NewHandler(HandlerOpts{Store: st, Runner: &fakeRunner{}})
	get := func() string {
		t.Helper()
		reads := st.reads
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/settings", nil))
		if res.Code != http.StatusOK || st.reads != reads+1 {
			t.Fatalf("Settings: status %d, binding reads %d; want 200 and one read", res.Code, st.reads-reads)
		}
		disk := settingsDiskSection(res.Body.String())
		if !strings.Contains(disk, "Download root: "+download) || strings.Contains(disk, legacy) || strings.Count(disk, `class="disk-row"`) != 1 {
			t.Fatalf("expected one download filesystem row and no legacy path: %q", disk)
		}
		return disk
	}
	if disk := get(); !strings.Contains(disk, "Saved comics: "+saved) {
		t.Errorf("current binding missing: %q", disk)
	}
	st.bindings = nil
	if disk := get(); strings.Contains(disk, saved) || strings.Contains(disk, "could not load saved bindings") {
		t.Errorf("removed binding still shown or absence treated as error: %q", disk)
	}
	st.bindings = []model.Binding{{ID: 1, Name: "Partial read", LibraryRoot: saved}}
	st.err = errors.New("binding read failed")
	if disk := get(); strings.Contains(disk, saved) || !strings.Contains(disk, "could not load saved bindings") {
		t.Errorf("failed binding read should warn, not report any destination: %q", disk)
	}
}

func TestSettingsDiskValidationErrorsUseSavedDestinations(t *testing.T) {
	saved, unsaved := t.TempDir(), filepath.Join(t.TempDir(), "not-created")
	st := &diskBindingStore{fakeStore: fakeStore{
		bindings: []model.Binding{{ID: 1, Name: "Saved comics", LibraryRoot: saved}, {ID: 2, Name: "Referenced", LibraryRoot: saved}},
	}}
	h := NewHandler(HandlerOpts{Store: st, Runner: &fakeRunner{}})
	for _, tc := range []struct {
		name, scheme, msg string
		bindingReadFails  bool
	}{
		{"rename", "{unsupported}", "Invalid rename scheme", false},
		{"referenced binding", "{series}/{series} - Ch.{chapter}.cbz", "the Default Binding picker", false},
		{"rename with failed binding read", "{unsupported}", "Invalid rename scheme", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st.err = nil
			if tc.bindingReadFails {
				st.err = errors.New("binding read failed")
			}
			download := t.TempDir()
			form := url.Values{
				"rename_scheme": {tc.scheme}, "default_binding_id": {"2"},
				"download_root": {download},
				"binding_id_1":  {"1"}, "binding_name_1": {"Unsaved comics"}, "binding_library_root_1": {unsaved},
			}
			res := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/settings", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			reads := st.reads
			h.ServeHTTP(res, req)
			body := res.Body.String()
			if res.Code != http.StatusBadRequest || st.reads != reads+1 || !strings.Contains(body, tc.msg) || !strings.Contains(body, `value="`+unsaved+`"`) || !strings.Contains(body, `value="Unsaved comics"`) {
				t.Fatalf("expected validation error and submitted editor values, status %d, binding reads %d", res.Code, st.reads-reads)
			}
			disk := settingsDiskSection(body)
			if !strings.Contains(disk, "Download root: "+download) || strings.Contains(disk, unsaved) || strings.Contains(disk, "Unsaved comics") {
				t.Fatalf("validation render did not keep saved destinations separate: %q", disk)
			}
			if tc.bindingReadFails {
				if strings.Contains(disk, saved) || !strings.Contains(disk, "could not load saved bindings") {
					t.Fatalf("failed binding read should report unavailable without probing destinations: %q", disk)
				}
			} else if !strings.Contains(disk, "Saved comics: "+saved) {
				t.Fatalf("missing saved binding in disk section: %q", disk)
			}
		})
	}
}

func TestSettingsDiskMissingBindingPathRemainsUnavailable(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	rows := buildDiskRows(nil, []model.Binding{{Name: "Offline", LibraryRoot: missing}})
	if len(rows) != 1 || rows[0].Err != "unavailable" || rows[0].BarClass != "bar-err" || rows[0].Free != "" || len(rows[0].Paths) != 1 || rows[0].Paths[0] != (diskPathEntry{Label: "Offline", Path: missing}) {
		t.Fatalf("expected missing destination without space reading, got %+v", rows)
	}
}
