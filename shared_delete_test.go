package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gavinmcfall/mangarr/internal/filer"
	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/poller"
	"github.com/gavinmcfall/mangarr/internal/recyclebin"
	"github.com/gavinmcfall/mangarr/internal/store"
	"github.com/gavinmcfall/mangarr/internal/web"
)

// Two sources can file into one library folder. Deleting one must not bin the
// other source's chapters.
func TestDeleteKeepsLibraryFolderSharedWithAnotherSource(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	lib := filepath.Join(root, "media", "library")
	if err := st.SaveBindings([]model.Binding{{Name: "Manga", LibraryRoot: lib}}); err != nil {
		t.Fatal(err)
	}
	bindings, err := st.ListBindings()
	if err != nil {
		t.Fatal(err)
	}
	f := filer.Filer{Mode: model.ModeHardlink, Scheme: "{series}/{series} - Ch.{chapter}.cbz", Imports: st}
	var ids []int64
	var files []string
	for i, source := range []string{"a", "b"} {
		dir := filepath.Join(root, "media", source, "Same")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		src := filepath.Join(dir, []string{"Ch. 1.cbz", "Ch. 2.cbz"}[i])
		if err := os.WriteFile(src, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		id, err := st.UpsertSeries(model.Series{Title: "Same", SourcePath: dir, Source: source, Status: model.StatusFiled})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SetSeriesCurrentBinding(id, &bindings[0].ID); err != nil {
			t.Fatal(err)
		}
		if err := f.File("Same", dir, lib); err != nil {
			t.Fatal(err)
		}
		ids, files = append(ids, id), append(files, src)
	}
	h := web.NewHandler(web.HandlerOpts{Store: st, Previewer: &poller.Poller{Store: st, Bindings: st, Settings: st},
		RecycleBin: &recyclebin.Bin{Root: filepath.Join(root, "bin")}})
	req := httptest.NewRequest(http.MethodPost, "/api/series/1/delete", strings.NewReader("delete_files=true"))
	req.SetPathValue("id", "1")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if ids[0] != 1 || rec.Code != http.StatusConflict {
		t.Errorf("shared folder delete: id %d, HTTP %d", ids[0], rec.Code)
	}
	// A duplicate row names the other source's file and must not remove it.
	if err := os.Link(files[1], filepath.Join(root, "media", "a", "Same", "Ch. 2.cbz")); err != nil {
		t.Fatal(err)
	}
	plans, err := f.Plan("Same", filepath.Join(root, "media", "a", "Same"), lib)
	if err != nil || len(plans) != 2 || plans[1].Owner != files[1] {
		t.Errorf("duplicate does not name its owner: %+v, %v", plans, err)
	}
	for _, path := range append(files, filepath.Join(lib, "Same", "Same - Ch.1.cbz"), filepath.Join(lib, "Same", "Same - Ch.2.cbz")) {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("file removed: %v", err)
		}
	}
}
