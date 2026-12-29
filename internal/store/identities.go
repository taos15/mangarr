package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/gavinmcfall/mangarr/internal/filer"
	"github.com/gavinmcfall/mangarr/internal/model"
)

// ErrIdentity marks an owner request that cannot be applied as submitted.
var ErrIdentity = errors.New("invalid series identity change")

// SeriesIdentity is one source of a series. Sources with the same Identity
// were linked by the owner; Candidates only share a normalized title.
type SeriesIdentity struct {
	ID, Identity              int64
	Title, Source, SourcePath string
	Preferred                 bool
	Aliases                   []string
	Linked, Candidates        []*SeriesIdentity
}

func migrateSeriesIdentities(tx *sql.Tx) error {
	var name string
	err := tx.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='series'`).Scan(&name)
	if err == sql.ErrNoRows {
		return nil // Migration-only fixtures may not create the legacy table.
	}
	if err != nil {
		return err
	}
	for _, q := range []string{
		`ALTER TABLE series ADD COLUMN identity_id INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE series ADD COLUMN preferred INTEGER NOT NULL DEFAULT 0`,
		`UPDATE series SET identity_id=id`,
		`CREATE TABLE series_aliases (
			series_id INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
			title TEXT NOT NULL, PRIMARY KEY(series_id, title))`,
		`INSERT INTO series_aliases SELECT id, title FROM series`,
		`CREATE TABLE series_separations (
			a INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE,
			b INTEGER NOT NULL REFERENCES series(id) ON DELETE CASCADE, PRIMARY KEY(a, b))`,
		`CREATE TABLE file_reviews (
			source TEXT PRIMARY KEY, source_dir TEXT NOT NULL, choice TEXT NOT NULL DEFAULT '',
			compared TEXT NOT NULL DEFAULT '', result TEXT NOT NULL DEFAULT '')`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// recordIdentity gives a new source its own identity and remembers every
// title it has carried.
func (s *Store) recordIdentity(id int64, title string) error {
	if _, err := s.db.Exec(`UPDATE series SET identity_id=id WHERE id=? AND identity_id=0`, id); err != nil {
		return err
	}
	if strings.TrimSpace(title) == "" {
		return nil
	}
	return s.AddSeriesAlias(id, title)
}

func (s *Store) AddSeriesAlias(id int64, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("%w: empty title", ErrIdentity)
	}
	_, err := s.db.Exec(`INSERT OR IGNORE INTO series_aliases VALUES (?,?)`, id, title)
	return err
}

func titleKey(title string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, title)
}

// SeriesIdentities returns every source with its links and undecided matches.
func (s *Store) SeriesIdentities() ([]*SeriesIdentity, error) {
	rows, err := s.db.Query(`SELECT s.id,s.identity_id,s.title,COALESCE(s.source,''),s.source_path,s.preferred,a.title
		FROM series s JOIN series_aliases a ON a.series_id=s.id ORDER BY s.id,a.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*SeriesIdentity
	groups := map[int64][]*SeriesIdentity{}
	keys := map[string][]*SeriesIdentity{}
	identityOf := map[int64]int64{}
	for rows.Next() {
		var row SeriesIdentity
		var alias string
		if err := rows.Scan(&row.ID, &row.Identity, &row.Title, &row.Source, &row.SourcePath, &row.Preferred, &alias); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1].ID != row.ID {
			out = append(out, &row)
			groups[row.Identity] = append(groups[row.Identity], &row)
			identityOf[row.ID] = row.Identity
		}
		current := out[len(out)-1]
		current.Aliases = append(current.Aliases, alias)
		if key := titleKey(alias); key != "" {
			keys[key] = append(keys[key], current)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	type pair struct{ a, b int64 }
	decided := map[pair]bool{}
	separations, err := s.db.Query(`SELECT a,b FROM series_separations`)
	if err != nil {
		return nil, err
	}
	defer separations.Close()
	for separations.Next() {
		var a, b int64
		if err := separations.Scan(&a, &b); err != nil {
			return nil, err
		}
		a, b = identityOf[a], identityOf[b]
		decided[pair{a, b}], decided[pair{b, a}] = true, true
	}
	if err := separations.Err(); err != nil {
		return nil, err
	}
	for _, current := range out {
		seen := map[int64]bool{}
		for _, member := range groups[current.Identity] {
			if member != current {
				current.Linked = append(current.Linked, member)
			}
			for _, alias := range member.Aliases {
				for _, other := range keys[titleKey(alias)] {
					if other.Identity != current.Identity && !seen[other.ID] && !decided[pair{current.Identity, other.Identity}] {
						seen[other.ID] = true
						current.Candidates = append(current.Candidates, other)
					}
				}
			}
		}
	}
	return out, nil
}

// LinkSeries joins id's sources to other's identity. No files are moved.
func (s *Store) LinkSeries(id, other int64) error {
	return s.identityTx(id, other, func(tx *sql.Tx, from, to int64) error {
		if from == to {
			return nil
		}
		if _, err := tx.Exec(`UPDATE series SET identity_id=?, preferred=0 WHERE identity_id=?`, to, from); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM series_separations WHERE a IN (SELECT id FROM series WHERE identity_id=?)
			AND b IN (SELECT id FROM series WHERE identity_id=?)`, to, to)
		return err
	})
}

// SeparateSeries records that two sources differ, unlinking id when needed.
func (s *Store) SeparateSeries(id, other int64) error {
	return s.identityTx(id, other, func(tx *sql.Tx, from, to int64) error {
		if from == to {
			if from == id {
				return fmt.Errorf("%w: this source holds the shared identity; separate the other source instead", ErrIdentity)
			}
			if _, err := tx.Exec(`UPDATE series SET identity_id=id, preferred=0 WHERE id=?`, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO series_separations VALUES (?,?)`, min(id, other), max(id, other))
		return err
	})
}

// PreferSeries makes id the preferred source of its identity, or clears it.
func (s *Store) PreferSeries(id int64, preferred bool) error {
	_, err := s.db.Exec(`UPDATE series SET preferred=(id=? AND ?)
		WHERE identity_id=(SELECT identity_id FROM series WHERE id=?)`, id, preferred, id)
	return err
}

func (s *Store) identityTx(id, other int64, apply func(tx *sql.Tx, from, to int64) error) error {
	if id == other {
		return fmt.Errorf("%w: choose a different series", ErrIdentity)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var from, to int64
	err = tx.QueryRow(`SELECT a.identity_id,b.identity_id FROM series a, series b WHERE a.id=? AND b.id=?`, id, other).Scan(&from, &to)
	if err == sql.ErrNoRows {
		return fmt.Errorf("%w: series no longer exists", ErrIdentity)
	}
	if err != nil {
		return err
	}
	if err := apply(tx, from, to); err != nil {
		return err
	}
	return tx.Commit()
}

// AdoptImport moves an import to the new path of the same file. When the old
// source folder is gone, a still unlinked new source continues its identity.
func (s *Store) AdoptImport(sourceDir string, f filer.Import) error {
	var id, old int64
	var oldDir string
	err := s.db.QueryRow(`SELECT n.id,o.id,o.source_path FROM file_imports i JOIN series o ON o.source_path=i.source_dir
		JOIN series n ON n.source_path=? WHERE i.destination=? AND n.identity_id=n.id AND n.identity_id<>o.identity_id
		AND NOT EXISTS(SELECT 1 FROM series_separations WHERE a=min(n.id,o.id) AND b=max(n.id,o.id))
		AND NOT EXISTS(SELECT 1 FROM series m WHERE m.identity_id=n.id AND m.id<>n.id)`, sourceDir, f.Destination).Scan(&id, &old, &oldDir)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		if _, statErr := os.Lstat(oldDir); os.IsNotExist(statErr) {
			if err := s.LinkSeries(id, old); err != nil {
				return err
			}
		}
	}
	return s.TransferImport(sourceDir, f)
}

// UnownedChapter returns the first CBZ or symlink at or below path that is not
// a settled import by sourcePath, or "" when every chapter there is its own.
// Unless path is a single file, any pending recovery of the source counts too.
func (s *Store) UnownedChapter(sourcePath, path string) (string, error) {
	var unowned string
	sourcePath = filepath.Clean(sourcePath)
	if info, err := os.Lstat(path); err != nil || info.IsDir() {
		err := s.db.QueryRow(`SELECT recovery FROM file_imports WHERE source_dir=? AND recovery<>'' LIMIT 1`, sourcePath).Scan(&unowned)
		if err != sql.ErrNoRows {
			return unowned, err
		}
	}
	err := filepath.WalkDir(path, func(file string, d os.DirEntry, err error) error {
		if err != nil {
			if file == path && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		link := d.Type()&os.ModeSymlink != 0
		if d.IsDir() || !link && !strings.EqualFold(filepath.Ext(file), ".cbz") {
			return nil
		}
		owner, err := s.ImportOwner(file, sourcePath)
		if err != nil {
			return err
		}
		if owner == nil || owner.SourceDir != sourcePath || !owner.Settled() {
			unowned = file
			return filepath.SkipAll
		}
		return nil
	})
	return unowned, err
}

// PlacementTitle is the title under which this source, or one linked to it,
// first filed into the library. Empty means nothing has been filed.
func (s *Store) PlacementTitle(sourceDir, libraryRoot string) (string, error) {
	var title string
	err := s.db.QueryRow(`SELECT title FROM file_imports WHERE library_root=? AND (source_dir=? OR source_dir IN (
		SELECT source_path FROM series WHERE identity_id<>0 AND identity_id=(SELECT identity_id FROM series WHERE source_path=?)))
		ORDER BY rowid LIMIT 1`, libraryRoot, sourceDir, sourceDir).Scan(&title)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return title, err
}

func (s *Store) ListReviews(sourceDir string) (map[string]filer.Review, error) {
	rows, err := s.db.Query(`SELECT source,choice,compared,result FROM file_reviews WHERE source_dir=?`, sourceDir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]filer.Review{}
	for rows.Next() {
		var source string
		var r filer.Review
		if err := rows.Scan(&source, &r.Choice, &r.Compared, &r.Result); err != nil {
			return nil, err
		}
		out[source] = r
	}
	return out, rows.Err()
}

func (s *Store) SaveComparison(source string, r filer.Review) error {
	_, err := s.db.Exec(`INSERT INTO file_reviews(source,source_dir,compared,result) VALUES (?,?,?,?)
		ON CONFLICT(source) DO UPDATE SET compared=excluded.compared, result=excluded.result`,
		source, filepath.Dir(source), r.Compared, r.Result)
	return err
}

// SetFileChoice persists the owner's answer for one contested source file.
func (s *Store) SetFileChoice(series model.Series, source, choice string) error {
	if filepath.Dir(source) != filepath.Clean(series.SourcePath) || choice != "" && choice != filer.ChoiceSkip && choice != filer.ChoiceKeepBoth {
		return fmt.Errorf("%w: unknown file or choice", ErrIdentity)
	}
	_, err := s.db.Exec(`INSERT INTO file_reviews(source,source_dir,choice) VALUES (?,?,?)
		ON CONFLICT(source) DO UPDATE SET choice=excluded.choice`, source, filepath.Dir(source), choice)
	return err
}
