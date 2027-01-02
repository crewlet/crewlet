package settingsfile

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/crewlet/crewlet/internal/hostbox"
)

const (
	// movingSuffix is what the node is in the middle of, and movingStaged the same on its way there.
	movingSuffix = ".moving"
	movingStaged = ".moving-next"
	// becomesSuffix is a text on its way to the file, to stay there.
	becomesSuffix = ".becomes"
)

// Moving is what a process of node left beside the file of a move that the node is in the middle of, nil for none. Whoever wrote it
// knows what it says.
func (f *File) Moving(node string) ([]byte, error) {
	if f.target == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(f.beside(node, movingSuffix))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("settingsfile: read what %s is in the middle of: %w", node, err)
	}
	return raw, nil
}

// SetMoving keeps raw as that, in the place of what was there, and nil takes it away. WHOLE OR NOT AT ALL, and there once it is answered:
// the next start goes by it, whatever ended this process.
func (f *File) SetMoving(node string, raw []byte) error {
	var err error
	switch {
	case f.target == "":
		err = errors.New("the file isn't one that a process can write beside")
	case raw == nil:
		if err = f.drop(node, []string{movingSuffix, movingStaged}); err == nil {
			err = hostbox.SyncDir(filepath.Dir(f.target))
		}
	default:
		err = f.put(node, movingSuffix, movingStaged, raw)
	}
	if err != nil {
		return fmt.Errorf("settingsfile: keep what %s is in the middle of beside %s: %w", node, f.path, err)
	}
	return nil
}

// Become puts text in the place of base, which the file holds, for good: nothing is kept to put back, and a change that was being tried
// is over. [ErrEdited] is a file that holds something else by now.
func (f *File) Become(node string, base, text []byte) error {
	if err := f.Replaceable(); err != nil {
		return err
	}
	if f.unheld != nil {
		return f.unheld
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	only := []string{becomesSuffix}
	err := f.drop(node, only) // What a process left there that was killed on the way.
	if err == nil {
		err = f.stage(f.beside(node, becomesSuffix), text)
	}
	if err == nil {
		err = f.become(node, base)
	}
	if err != nil {
		return fmt.Errorf("settingsfile: replace %s: %w", f.path, errors.Join(err, f.drop(node, only)))
	}
	return nil
}

// become has the file be the text that lies ready. Under mu.
func (f *File) become(node string, base []byte) error {
	now, err := f.Now()
	if err != nil {
		return err
	}
	if now.target != f.target || !bytes.Equal(now.text, base) {
		return ErrEdited
	}
	if err = os.Rename(f.beside(node, becomesSuffix), f.target); err != nil {
		return err
	}
	return hostbox.SyncDir(filepath.Dir(f.target))
}
