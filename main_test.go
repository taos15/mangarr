package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gavinmcfall/mangarr/internal/health"
	"github.com/gavinmcfall/mangarr/internal/model"
	"github.com/gavinmcfall/mangarr/internal/store"
)

func TestLibraryRootsHealthUsesPersistedBindings(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "mangarr.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	root := t.TempDir()
	if err := st.SaveBindings([]model.Binding{{Name: "Manga", LibraryRoot: root}}); err != nil {
		t.Fatal(err)
	}
	settings, err := st.GetSettings()
	if err != nil || len(settings.LibraryRoots) != 0 {
		t.Fatalf("expected empty legacy roots, got %+v, %v", settings.LibraryRoots, err)
	}
	check := libraryRootsHealthCheck(st)
	if got := check.Run(context.Background()); got.Status != health.StatusOK {
		t.Fatalf("expected writable persisted binding, got %s: %s", got.Status, got.Message)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatalf("probe left entries: %v (read error: %v)", entries, err)
	}
	settings.LibraryRoots = map[model.ContentType]string{model.TypeManga: root}
	if err := st.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveBindings([]model.Binding{{Name: "Manga", LibraryRoot: filepath.Join(root, "missing")}}); err != nil {
		t.Fatal(err)
	}
	if got := check.Run(context.Background()); got.Status != health.StatusWarn {
		t.Fatalf("expected new binding to override writable legacy path, got %+v", got)
	}
	if err := st.SaveBindings(nil); err != nil {
		t.Fatal(err)
	}
	if got := check.Run(context.Background()); got.Status != health.StatusError {
		t.Fatalf("expected no fallback to legacy path, got %+v", got)
	}
}

func TestLibraryRootsHealthUsesMigratedBindings(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mangarr.db")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	// Present a v1 settings row and rerun the real v1-to-bindings migration.
	if err := st.SaveSettings(model.Settings{
		LibraryRoots:       map[model.ContentType]string{model.TypeManga: root},
		KavitaLibIDsByType: map[model.ContentType]int64{model.TypeManga: 1},
	}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_versions WHERE version = 2`); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	bindings, err := st.ListBindings()
	if err != nil || len(bindings) != 1 || bindings[0].LibraryRoot != root {
		t.Fatalf("expected one migrated destination, got %+v, %v", bindings, err)
	}
	settings, err := st.GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	settings.LibraryRoots[model.TypeManga] = filepath.Join(root, "stale")
	if err := st.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if got := libraryRootsHealthCheck(st).Run(context.Background()); got.Status != health.StatusOK {
		t.Fatalf("expected migrated destination despite conflicting legacy setting, got %+v", got)
	}
}
