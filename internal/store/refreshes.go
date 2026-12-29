package store

import (
	"database/sql"
	"path/filepath"
)

func migrateReaderRefreshes(tx *sql.Tx) error {
	for _, q := range []string{
		`ALTER TABLE bindings ADD COLUMN komga_lib_id TEXT NOT NULL DEFAULT ''`,
		`CREATE TABLE reader_refreshes (reader TEXT NOT NULL, path TEXT NOT NULL, PRIMARY KEY(reader, path))`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// MarkLibraryChanged records that readers have not seen a change at or below path.
func (s *Store) MarkLibraryChanged(path string) error {
	path = filepath.Clean(path)
	_, err := s.db.Exec(`INSERT OR IGNORE INTO reader_refreshes VALUES ('kavita',?),('komga',?)`, path, path)
	return err
}

// PendingRefreshes returns the changed paths each reader has yet to be told about.
func (s *Store) PendingRefreshes() (map[string][]string, error) {
	rows, err := s.db.Query(`SELECT reader, path FROM reader_refreshes ORDER BY path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var reader, path string
		if err := rows.Scan(&reader, &path); err != nil {
			return nil, err
		}
		out[reader] = append(out[reader], path)
	}
	return out, rows.Err()
}

func (s *Store) FinishRefresh(reader, path string) error {
	_, err := s.db.Exec(`DELETE FROM reader_refreshes WHERE reader=? AND path=?`, reader, path)
	return err
}
