//go:build !linux && !darwin

package main

import "errors"

// renameNoReplace knows no such rename here ([noSuchRename]): the note helper is
// built for Linux and macOS, and compiled elsewhere only for the tree's build.
func renameNoReplace(from, to string) error { return renamed(from, to, errors.ErrUnsupported) }

// exchangeNames knows no such rename here ([noSuchRename]).
func exchangeNames(a, b string) error { return renamed(a, b, errors.ErrUnsupported) }
