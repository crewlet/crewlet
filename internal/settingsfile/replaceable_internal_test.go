package settingsfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// A FILE IS REPLACED ONLY WHERE THE NEW ONE IS AS THE OLD ONE WAS, and otherwise a person is told what
// keeps it from that, the first thing they have to put right.
//
// Mutation: drop any one case.
func TestAFileIsReplacedOnlyWhereNothingButItsTextChanges(t *testing.T) {
	t.Parallel()
	own := lying{file: true, dir: "/etc/crewlet", owner: 4242001, group: 4242002, user: 4242001, groups: []int{7, 4242002}}
	for name, tc := range map[string]struct {
		but  func(*lying)
		want string
	}{
		"its own":              {func(*lying) {}, ""},
		"a pipe":               {func(l *lying) { l.file = false }, "is no file"},
		"a mount of its own":   {func(l *lying) { l.mounted = true }, "mount the folder it is in instead"},
		"a read-only folder":   {func(l *lying) { l.closed = unix.EROFS }, "/etc/crewlet, is mounted to be read only"},
		"somebody's folder":    {func(l *lying) { l.closed = unix.EACCES }, "runs as user 4242001, who may not write to its folder, /etc/crewlet"},
		"a folder that is ill": {func(l *lying) { l.closed = unix.EIO }, "takes no other file: input/output error"},
		"somebody's file":      {func(l *lying) { l.owner = 4242003 }, "it is user 4242003's, and the engine runs as user 4242001"},
		"another group's":      {func(l *lying) { l.group = 4242003 }, "it is the group 4242003's, which user 4242001 isn't in"},
		"anybody's, for root":  {func(l *lying) { l.user, l.owner, l.group = 0, 4242003, 4242003 }, ""},
		"no mount, for root":   {func(l *lying) { l.user, l.mounted = 0, true }, "mount the folder"},
		"no folder, for root":  {func(l *lying) { l.user, l.closed = 0, unix.EROFS }, "read only"},
	} {
		l := own
		tc.but(&l)
		if got := l.why(); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// WHETHER A FILE CAN BE REPLACED IS WHAT TRYING IT WOULD SHOW, whoever this process runs as: root may write
// to a folder that is closed to everybody else. And where no file can be put, no lock can, which is no
// failure.
//
// Mutation: ask for nothing but a folder that can be read; fail where no lock can be put.
func TestAFileIsReplaceableWhereItsFolderTakesAnother(t *testing.T) {
	t.Parallel()
	for _, mode := range []os.FileMode{0o700, 0o500} {
		dir := t.TempDir()
		at := filepath.Join(dir, "crewlet.yaml")
		if err := os.WriteFile(at, []byte("node:\n  id: a\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := Read(at)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		_, tried := os.CreateTemp(dir, "")
		var fixed *Fixed
		if err = file.Replaceable(); errors.As(err, &fixed) != (tried != nil) || err != nil && fixed == nil {
			t.Errorf("in a folder of mode %o: %v, and putting a file there: %v", mode, err, tried)
		}
		if err = file.Hold(t.Context(), "node-a"); err != nil || (file.release == nil) != (tried != nil) {
			t.Errorf("in a folder of mode %o it holds its lock %t (%v), and putting a file there: %v", mode,
				file.release != nil, err, tried)
		}
		file.Release()
		if err = os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

// A FILE THAT IS GONE IS NO ANSWER: what keeps it from being replaced is told of one that is there.
//
// Mutation: call it fixed.
func TestAFileThatIsGoneIsNeitherReplaceableNorFixed(t *testing.T) {
	t.Parallel()
	at := filepath.Join(t.TempDir(), "crewlet.yaml")
	if err := os.WriteFile(at, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := Read(at)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(at); err != nil {
		t.Fatal(err)
	}
	var fixed *Fixed
	if err = file.Replaceable(); !errors.Is(err, os.ErrNotExist) || errors.As(err, &fixed) {
		t.Errorf("a file that is gone: %v", err)
	}
}
