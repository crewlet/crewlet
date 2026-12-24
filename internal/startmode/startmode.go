// Package startmode keeps the mode a node's next start was asked to run in, for that
// start alone (statelog.MaintenanceMode).
//
// A restart in maintenance mode is one start's: whoever asked for it wants the node back
// as its command line says at the start after. So the mode is not in what starts the
// node but in a file beside the node's store, which works the same below Crewlet's own
// parent process, under systemd and on Kubernetes, and none of them has to know of it.
//
// IT WINS OVER THE COMMAND LINE, `normal` over `-mode maintenance` included, and is
// forgotten once an engine has started in it. One that fails first leaves it for the
// next try: a node sent into maintenance doesn't come up at work because its first
// start failed.
package startmode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/statelog"
)

// fileName is the file, in the folder of the node's store.
const fileName = "next-start-mode"

// File is where one node keeps the mode of its next start.
type File struct{ path string }

// Beside is the file of the node whose store is at store.
func Beside(store string) File { return File{path: filepath.Join(filepath.Dir(store), fileName)} }

// Ask has the next start run in mode, and as its command line says for an empty one.
func (f File) Ask(mode statelog.MaintenanceMode) error {
	if mode == "" {
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("startmode: forget the next start's mode: %w", err)
		}
		return nil
	}
	if err := hostbox.ReplaceFile(f.path, strings.NewReader(string(mode)+"\n")); err != nil {
		return fmt.Errorf("startmode: keep the next start's mode: %w", err)
	}
	return nil
}

// Asked is the mode this start was asked to run in, empty where nobody asked. An error
// is a file that can't be read or names no mode this build knows.
func (f File) Asked() (statelog.MaintenanceMode, error) {
	raw, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("startmode: read the mode this start was asked for: %w", err)
	}
	mode := statelog.MaintenanceMode(strings.TrimSpace(string(raw)))
	if !mode.Valid() {
		return "", fmt.Errorf("startmode: %s names %q, which is no mode this build knows", f.path, mode)
	}
	return mode, nil
}
