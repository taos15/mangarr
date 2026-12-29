package store

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/gavinmcfall/mangarr/internal/filer"
)

// ImportOwner returns the import recorded at destination, or nil. Preferred is
// set when sourceDir is linked to the owner and is its preferred source.
func (s *Store) ImportOwner(destination, sourceDir string) (*filer.Owner, error) {
	var o filer.Owner
	err := s.db.QueryRow(`SELECT source,destination,mode,title,before_id,after_id,recovery,staged_id,source_dir,
		EXISTS(SELECT 1 FROM series a JOIN series b ON a.identity_id=b.identity_id
			WHERE a.source_path=? AND b.source_path=source_dir AND a.id<>b.id AND a.preferred AND a.identity_id<>0)
		FROM file_imports WHERE destination=?`, sourceDir, destination).
		Scan(&o.Source, &o.Destination, &o.Mode, &o.Title, &o.Before, &o.After, &o.Recovery, &o.Staged, &o.SourceDir, &o.Preferred)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return &o, err
}

// TransferImport reassigns an existing destination, keeping its row order.
func (s *Store) TransferImport(sourceDir string, f filer.Import) error {
	res, err := s.db.Exec(`UPDATE file_imports SET source_dir=?,source=?,mode=?,before_id=?,after_id=?,recovery=?,staged_id=?
		WHERE destination=?`, sourceDir, f.Source, f.Mode, f.Before, f.After, f.Recovery, f.Staged, f.Destination)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return fmt.Errorf("transfer import of %s: %d rows: %w", f.Destination, n, errors.Join(err, sql.ErrNoRows))
	}
	return nil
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
	// The filer never writes over a live file, so another record for this
	// destination describes a source and library file that no longer exist.
	if _, err := s.db.Exec(`DELETE FROM file_imports WHERE destination=? AND source<>?`, f.Destination, f.Source); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO file_imports VALUES (?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(source_dir,library_root,source) DO UPDATE SET mode=excluded.mode,
		before_id=excluded.before_id, after_id=excluded.after_id, recovery=excluded.recovery, staged_id=excluded.staged_id`,
		sourceDir, libraryRoot, f.Source, f.Destination, f.Mode, f.Title, f.Before, f.After, f.Recovery, f.Staged)
	return err
}
