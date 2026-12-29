package filer

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

// errDifferentContent is a completed comparison, not a failure to read.
var errDifferentContent = errors.New("different content, possibly another translation or edition")

type cbzEntry struct {
	name string
	sum  [sha256.Size]byte
}

// ComicInfo is the only exception. Compare names, order and decompressed
// bytes of all other entries, including files that are not images.
func compareCBZ(source, destination string, needInfo bool) error {
	a, _, err := cbzContent(source)
	if err != nil {
		return fmt.Errorf("source CBZ: %w", err)
	}
	b, enriched, err := cbzContent(destination)
	if err != nil {
		return fmt.Errorf("library CBZ: %w", err)
	}
	if needInfo && !enriched {
		return fmt.Errorf("library replacement has no ComicInfo.xml")
	}
	if len(a) != len(b) {
		return fmt.Errorf("%w: archives have different non-ComicInfo entries", errDifferentContent)
	}
	for i := range a {
		if a[i] != b[i] {
			return fmt.Errorf("%w: archives differ in non-ComicInfo content or order", errDifferentContent)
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

// keepsComicInfo refuses to put source in place of a library archive whose
// ComicInfo.xml it does not carry byte for byte.
func keepsComicInfo(source, destination string) error {
	want, err := comicInfo(destination)
	if err != nil || want == nil {
		return err
	}
	got, err := comicInfo(source)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, got) {
		return fmt.Errorf("library ComicInfo.xml is missing or different in the preferred source")
	}
	return nil
}

func comicInfo(path string) ([]byte, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer z.Close()
	for _, e := range z.File {
		if strings.EqualFold(e.Name, "ComicInfo.xml") {
			r, err := e.Open()
			if err != nil {
				return nil, err
			}
			defer r.Close()
			return io.ReadAll(io.LimitReader(r, 1<<20+1)) // validComicInfo's limit
		}
	}
	return nil, nil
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
