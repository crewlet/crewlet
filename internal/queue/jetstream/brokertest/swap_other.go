//go:build !linux && !darwin

package brokertest

import (
	"errors"
	"runtime"
)

// swap is refused: two renames would leave a's name missing between them ([loop]).
func swap(_, _ string) error {
	return errors.New("exchanging two names in one step is not written for " + runtime.GOOS)
}
