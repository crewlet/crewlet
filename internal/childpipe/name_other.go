//go:build !unix

package childpipe

import "errors"

// name names nothing: no pipe is handed to a child here.
func name(int, int) (string, error) {
	return "", errors.New("this platform hands a child process no pipe")
}

// keep is never reached: no descriptor here has a name.
func keep(int) {}
