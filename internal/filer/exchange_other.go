//go:build !linux

package filer

import (
	"errors"
	"os"
)

const canExchange = false

func exchange(_, _ string) error {
	return errors.New("atomic archive exchange is unsupported on this platform")
}

func leaseDisplaced(_ string) (*os.File, error) {
	return nil, errors.New("archive leases are unsupported on this platform")
}

func checkLease(_ *os.File) error { return errRepairDeferred }
