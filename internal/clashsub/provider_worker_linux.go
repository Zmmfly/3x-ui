package clashsub

import (
	"errors"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func limitProviderWorkerMemory() error {
	// The Go runtime and race detector reserve writable maps at startup.
	// Limit additional private writable memory after those reservations.
	stat, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return err
	}
	fields := strings.Fields(string(stat))
	if len(fields) < 6 {
		return errors.New("could not read worker address-space accounting")
	}
	pages, err := strconv.ParseUint(fields[5], 10, 64)
	if err != nil {
		return err
	}
	ceiling := pages*uint64(os.Getpagesize()) + providerWorkerMemory
	var r unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_DATA, &r); err != nil {
		return err
	}
	if r.Cur <= ceiling {
		return nil
	}
	r.Cur = ceiling
	return unix.Setrlimit(unix.RLIMIT_DATA, &r)
}
