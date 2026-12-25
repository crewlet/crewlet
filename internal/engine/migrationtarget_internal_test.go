package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// tierAFile is a Tier A file that loads, with rest from its seventh line on.
// The stream directory it names is never opened.
func tierAFile(t *testing.T, rest string) string {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatalf("no randomness for the test keyring: %v", err)
	}
	return "stream:\n  store_dir: /var/lib/crewlet/stream\nsecrets:\n  active_key_id: test\n  keys:\n    - {id: test, material: \"" +
		secrets.EncodeKey(key) + "\"}\n" + rest
}

// ONLY A REGULAR FILE OF AT MOST 1 MiB IS READ AS A MIGRATION'S TARGET, and
// each refusal names the path and what is wrong with it. A target that passes
// is refused by the rule after it, that it names no bucket: so is a file at the
// bound, and one reached through a link, as a mounted Secret's is.
//
// Mutations, each red: drop the regular-file check, the empty one, the bound,
// or O_NONBLOCK, where the pipe never answers; count the byte past the bound
// as over it, and the file at it is refused.
func TestAMigrationTargetIsARegularFileWithinItsBound(t *testing.T) {
	t.Parallel()
	const read = `names the "nats" backend`
	write := func(content string) func(string) error {
		return func(path string) error { return os.WriteFile(path, []byte(content), 0o600) }
	}
	nats := tierAFile(t, "store:\n  objects:\n    backend: nats\n")
	atBound := nats + "#" + strings.Repeat("x", migrationTargetMax-len(nats)-1)
	for name, tc := range map[string]struct {
		make func(path string) error
		says string
	}{
		"a Tier A file":         {write(nats), read},
		"a file at the bound":   {write(atBound), read},
		"a file past the bound": {write(atBound + "x"), "is larger than 1 MiB"},
		"an empty file":         {write(""), "is empty"},
		"no file":               {func(string) error { return nil }, "cannot be opened"},
		"a directory":           {func(path string) error { return os.Mkdir(path, 0o700) }, "is not a regular file"},
		"a pipe nobody writes":  {func(path string) error { return syscall.Mkfifo(path, 0o600) }, "is not a regular file"},
		"a link to a directory": {func(path string) error { return os.Symlink(filepath.Dir(path), path) }, "is not a regular file"},
		"a link to a Tier A file": {func(path string) error {
			return errors.Join(write(nats)(path+".data"), os.Symlink(path+".data", path))
		}, read},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _, _, _, _ := migrationNode(t, statelog.ModeNormal)
			path := filepath.Join(t.TempDir(), "target.yaml")
			if err := tc.make(path); err != nil {
				t.Fatal(err)
			}
			answered := make(chan error, 1)
			go func() {
				_, err := e.MigrateObjects(t.Context(), ObjectMigration{Target: path})
				answered <- err
			}()
			select {
			case err := <-answered:
				if !errors.Is(err, ErrMigrationRefused) || !strings.Contains(err.Error(), tc.says) ||
					(tc.says != read && !strings.Contains(err.Error(), path)) {
					t.Fatalf("answered %v, want a refusal of %s saying %q", err, path, tc.says)
				}
			// Only an open that waits for the pipe's writer gets here: a megabyte
			// read by nine engines at once under the race detector takes seconds.
			case <-time.After(time.Minute): //fixedwait:liveness
				t.Fatal("the target has not been answered in a minute")
			}
		})
	}
	e, _, _, _, _ := migrationNode(t, statelog.ModeNormal)
	if _, err := e.MigrateObjects(t.Context(), ObjectMigration{Target: "relative.yaml"}); !errors.Is(err, ErrMigrationRefused) ||
		!strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("a relative target answered %v", err)
	}
}

// A TARGET THAT DOES NOT LOAD IS REFUSED BY SETTING, KIND AND LINE, never with
// a value of the file, which may be a credential. A document wrong at more
// places than a refusal names counts the rest.
//
// Mutations, each red: say the rules' own words, and a value is in the
// refusal; name every fault, and the last document has no count.
func TestAMigrationTargetThatDoesNotLoadIsRefusedWithoutItsValues(t *testing.T) {
	t.Parallel()
	const value = "do-not-say"
	for name, tc := range map[string]struct {
		content string
		says    []string
	}{
		"a value outside its set": {tierAFile(t, "store:\n  objects:\n    backend: "+value+"\n"),
			[]string{"store.objects.backend (unknown_value)"}},
		"text where a number belongs": {tierAFile(t, "api:\n  port: "+value+"\n"),
			[]string{"api.port on line 8 (shape)"}},
		"a key of another file": {tierAFile(t, "password: "+value+"\n"),
			[]string{"password on line 7 (unknown_field)"}},
		"no mapping": {value + "\n", []string{"the document (shape)"}},
		"no YAML":    {"a: *" + value + "\n", []string{"the document", "(shape)"}},
		"another file whole": {"a: " + value + "\nb: 1\nc: 1\nd: 1\ne: 1\nf: 1\ng: 1\n",
			[]string{"a on line 1 (unknown_field)", "e on line 5 (unknown_field)", "and 2 more"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, _, _, _, _ := migrationNode(t, statelog.ModeNormal)
			path := filepath.Join(t.TempDir(), "target.yaml")
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := e.MigrateObjects(t.Context(), ObjectMigration{Target: path})
			if !errors.Is(err, ErrMigrationRefused) {
				t.Fatalf("answered %v, want a refusal", err)
			}
			for _, says := range append(tc.says, path) {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal %q does not say %q", err, says)
				}
			}
			if strings.Contains(err.Error(), value) {
				t.Errorf("the refusal %q says a value of the file", err)
			}
		})
	}
}
