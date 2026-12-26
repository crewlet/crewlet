package settingsfile_test

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/crewlet/crewlet/internal/settingsfile"
)

// letsIn is an access list as the kernel keeps it (linux/posix_acl_xattr.h) by which the user of that id may read a
// file besides its owner, who may write to it too.
func letsIn(id uint32) []byte {
	const (
		version                                = 2
		owner, user, group, mask, other        = 0x01, 0x02, 0x04, 0x10, 0x20
		nobody                          uint32 = 1<<32 - 1
		read, write                     uint16 = 4, 2
	)
	list := binary.LittleEndian.AppendUint32(nil, version)
	for _, entry := range []struct {
		tag, may uint16
		id       uint32
	}{{owner, read | write, nobody}, {user, read, id}, {group, 0, nobody}, {mask, read, nobody}, {other, 0, nobody}} {
		list = binary.LittleEndian.AppendUint16(list, entry.tag)
		list = binary.LittleEndian.AppendUint16(list, entry.may)
		list = binary.LittleEndian.AppendUint32(list, entry.id)
	}
	return list
}

// WHO MAY READ THE FILE BY ITS ACCESS LIST STILL MAY, before the change and after it is taken back; and nobody else
// does, whom the folder lets into every new file.
//
// Mutations: leave the list behind; leave the folder's on the new file.
func TestAChangedFileKeepsItsAccessList(t *testing.T) {
	t.Parallel()
	const access, everyNew = "system.posix_acl_access", "system.posix_acl_default"
	for name, its := range map[string][]byte{"a list of its own": letsIn(4242), "none": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			at := filepath.Join(dir, "crewlet.yaml")
			write(t, at, was)
			if its != nil {
				if err := unix.Setxattr(at, access, its, 0); err != nil {
					t.Fatalf("give the file an access list, which its file system has to have: %v", err)
				}
			}
			if err := unix.Setxattr(dir, everyNew, letsIn(1717), 0); err != nil {
				t.Fatalf("have the folder let somebody into every new file: %v", err)
			}
			has := func(when string) {
				t.Helper()
				list := make([]byte, 1<<10)
				size, err := unix.Getxattr(at, access, list)
				switch {
				case errors.Is(err, unix.ENODATA):
					size = 0
				case err != nil:
					t.Fatal(err)
				}
				if !slices.Equal(list[:size], its) {
					t.Errorf("%s the file lets in %x, want %x", when, list[:size], its)
				}
			}
			mode := func() os.FileMode {
				is, err := os.Stat(at)
				if err != nil {
					t.Fatal(err)
				}
				return is.Mode()
			}
			before := mode()
			file := settingsAt(t, dir, "crewlet.yaml")
			if err := file.Hold(t.Context(), "a"); err != nil {
				t.Fatal(err)
			}
			if err := file.Make("a", []byte(was), []byte(is), byAda()); err != nil {
				t.Fatal(err)
			}
			has("changed,")
			if now := mode(); now != before {
				t.Errorf("changed, the file is %v, want %v", now, before)
			}
			engine, _ := follows(t, file, at, (*settingsfile.File).Begin)
			if next, _ := follows(t, engine, at, (*settingsfile.File).Begin); string(next.Text()) != was {
				t.Fatalf("the change isn't taken back: %q", next.Text())
			}
			has("taken back,")
		})
	}
}
