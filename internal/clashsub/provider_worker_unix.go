//go:build unix && !linux

package clashsub

import "golang.org/x/sys/unix"

// Lower the worker's data limit and retain any tighter administrator limit.
func limitProviderWorkerMemory() error {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_DATA, &limit); err != nil {
		return err
	}
	if limit.Cur >= 0 && limit.Cur <= providerWorkerMemory {
		return nil
	}
	limit.Cur = providerWorkerMemory
	return unix.Setrlimit(unix.RLIMIT_DATA, &limit)
}
