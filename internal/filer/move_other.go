//go:build !linux && !darwin && !windows

package filer

import (
	"errors"
	"os"
)

func moveExclusive(_, _ string) error {
	return errors.New("safe exclusive move is unsupported on this platform")
}

func publishCopy(src, dst string) error { return os.Link(src, dst) }
