//go:build !linux

package mailserver

import "os"

func nameless(folder string) (*os.File, error) { return unnamed(folder) }
