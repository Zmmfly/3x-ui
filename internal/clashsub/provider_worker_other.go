//go:build !unix && !windows

package clashsub

import "errors"

func limitProviderWorkerMemory() error {
	return errors.New("provider override process memory limits unavailable on this platform")
}
