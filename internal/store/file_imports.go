package store

import (
	"database/sql"

	"github.com/gavinmcfall/mangarr/internal/filer"
)

func (s *Store) ImportOwner(destination string) (string, error) {
	var source string
	err := s.db.QueryRow(`SELECT source FROM file_imports WHERE destination=?`, destination).Scan(&source)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return source, err
}

func migrateFileImports(tx *sql.Tx) error {
	_, err := tx.Exec(`CREATE TABLE file_imports (
		source_dir TEXT NOT NULL, library_root TEXT NOT NULL,
		source TEXT NOT NULL, destination TEXT NOT NULL, mode TEXT NOT NULL, title TEXT NOT NULL,
		before_id TEXT NOT NULL, after_id TEXT NOT NULL, recovery TEXT NOT NULL, staged_id TEXT NOT NULL,
		PRIMARY KEY(source_dir, library_root, source), UNIQUE(destination)
	)`)
	return err
}

func (s *Store) ListImports(sourceDir, libraryRoot string) ([]filer.Import, error) {
	rows, err := s.db.Query(`SELECT source,destination,mode,title,before_id,after_id,recovery,staged_id
		FROM file_imports WHERE source_dir=? AND library_root=? ORDER BY rowid`, sourceDir, libraryRoot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []filer.Import
	for rows.Next() {
		var f filer.Import
		if err := rows.Scan(&f.Source, &f.Destination, &f.Mode, &f.Title, &f.Before, &f.After, &f.Recovery, &f.Staged); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func (s *Store) SaveImport(sourceDir, libraryRoot string, f filer.Import) error {
	_, err := s.db.Exec(`INSERT INTO file_imports VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(source_dir,library_root,source) DO UPDATE SET mode=excluded.mode,
		before_id=excluded.before_id, after_id=excluded.after_id, recovery=excluded.recovery, staged_id=excluded.staged_id`,
		sourceDir, libraryRoot, f.Source, f.Destination, f.Mode, f.Title, f.Before, f.After, f.Recovery, f.Staged)
	return err
}
