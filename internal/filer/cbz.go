package filer

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

type cbzEntry struct {
	name string
	sum  [sha256.Size]byte
}

// ComicInfo is the only exception. Compare names, order and decompressed
// bytes of all other entries, including files that are not images.
func compareCBZ(source, destination string) error {
	a, _, err := cbzContent(source)
	if err != nil {
		return fmt.Errorf("source CBZ: %w", err)
	}
	b, enriched, err := cbzContent(destination)
	if err != nil {
		return fmt.Errorf("library CBZ: %w", err)
	}
	if !enriched {
		return fmt.Errorf("library replacement has no ComicInfo.xml")
	}
	if len(a) != len(b) {
		return fmt.Errorf("managed archives have different non-ComicInfo entries")
	}
	for i := range a {
		if a[i] != b[i] {
			return fmt.Errorf("managed archives differ in non-ComicInfo content or order")
		}
	}
	return nil
}

func cbzContent(path string) ([]cbzEntry, bool, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, false, err
	}
	defer z.Close()
	seen := make(map[string]bool, len(z.File))
	entries := make([]cbzEntry, 0, len(z.File))
	// Cap decompression work for an individual changed candidate.
	remaining := int64(4 << 30)
	for _, e := range z.File {
		name := strings.ToLower(e.Name)
		if seen[name] {
			return nil, false, fmt.Errorf("duplicate ZIP entry %q", e.Name)
		}
		seen[name] = true
		if e.UncompressedSize64 > uint64(remaining) {
			return nil, false, fmt.Errorf("CBZ comparison exceeds size limit")
		}
		r, err := e.Open()
		if err != nil {
			return nil, false, err
		}
		if name == "comicinfo.xml" {
			err = validComicInfo(r)
		} else {
			h := sha256.New()
			var n int64
			n, err = io.Copy(h, io.LimitReader(r, remaining+1))
			if n > remaining {
				err = fmt.Errorf("CBZ comparison exceeds size limit")
			}
			entries = append(entries, cbzEntry{e.Name, [sha256.Size]byte(h.Sum(nil))})
		}
		_ = r.Close()
		if err != nil {
			return nil, false, err
		}
		remaining -= int64(e.UncompressedSize64)
	}
	if len(entries) == 0 {
		return nil, false, fmt.Errorf("no non-ComicInfo entries")
	}
	return entries, seen["comicinfo.xml"], nil
}

func validComicInfo(r io.Reader) error {
	const max = 1 << 20
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return err
	}
	var meta struct {
		XMLName xml.Name `xml:"ComicInfo"`
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	if len(b) > max || d.Decode(&meta) != nil || len(bytes.TrimSpace(b[d.InputOffset():])) != 0 {
		return fmt.Errorf("invalid ComicInfo.xml")
	}
	return nil
}
