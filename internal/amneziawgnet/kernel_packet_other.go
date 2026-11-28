//go:build !linux

package amneziawgnet

import (
	"errors"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
)

type KernelRelay struct{}

func StartKernelRelay(string, amneziawg.Instance) (*KernelRelay, error) {
	return nil, errors.New("kernel AmneziaWG routing requires Linux")
}
func (*KernelRelay) Close() {}

func (*KernelRelay) Update(amneziawg.Instance) {}
