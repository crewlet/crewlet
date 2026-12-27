//go:build !linux

package host

// confine gives nothing up here, and starts nothing again. Both walls are Linux's, and
// the host says that they are missing ([Host.sayUnlocked]).
func confine(settings) error {
	yield()
	return nil
}

func refuseStarts() error { return nil }

func giveUp() (string, error) { return "", nil }
