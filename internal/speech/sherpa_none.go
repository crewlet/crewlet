//go:build !(linux || darwin)

package speech

import "errors"

var errNoLibrary = errors.New("speech: this build carries no recognizer library")

// openLibrary has no library to open off linux and darwin.
func openLibrary(string) error { return errNoLibrary }

// loadRecognizer has none to load there.
func loadRecognizer(string, Model, string) (recognizer, error) { return nil, errNoLibrary }
