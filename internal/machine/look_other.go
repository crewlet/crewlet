//go:build !linux && !darwin

package machine

import (
	"errors"
	"fmt"
	"runtime"
)

// newLook measures nothing here, and [StatVolume] refuses: no release target
// is such a platform (internal/store's platform.go refuses to compile off
// linux and darwin and is the one place the supported set is named). This file
// lets another platform compile this package and reach that message.
func newLook() func([]Dir) (look, error) {
	return func([]Dir) (look, error) {
		return look{stands: Reading{System: System{OS: runtime.GOOS, Arch: runtime.GOARCH}}}, unsupported()
	}
}

// StatVolume refuses; see newLook.
func StatVolume(string) (VolumeStat, error) { return VolumeStat{}, unsupported() }

func unsupported() error {
	return fmt.Errorf("machine: %s is not measured: %w", runtime.GOOS, errors.ErrUnsupported)
}
