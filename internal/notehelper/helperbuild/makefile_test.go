package helperbuild_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A MAKE-BUILT ENGINE IS STAMPED WITH THE DIGEST ITS HELPERS WERE BUILT FROM:
// `make notehelper` and `make install` write the digest of the helpers they
// build, and `make crewlet` and `make install` stamp the engine with that file
// into helpersource's variable, typed out in the Makefile, where a rename of
// the variable or the file would build an engine that refuses every helper.
// Mutations, red: rename the variable in NOTEHELPER_STAMP; drop the stamp from
// crewlet or install; drop -digest-file from notehelper or install.
func TestAMakeBuiltEngineIsStampedWithItsHelpersDigest(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	vars, recipes := map[string]string{}, map[string]string{}
	target := ""
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\\\n", " "), "\n") {
		switch {
		case strings.HasPrefix(line, "\t") && target != "":
			recipes[target] += line + "\n"
		case !strings.HasPrefix(line, "#") && (strings.Contains(line, " := ") || strings.Contains(line, " = ")):
			name, value, _ := strings.Cut(strings.Replace(line, " := ", " = ", 1), " = ")
			vars[name], target = value, ""
		case strings.Contains(line, ":") && !strings.HasPrefix(line, "#"):
			target, _, _ = strings.Cut(line, ":")
		default:
			target = ""
		}
	}
	if vars["NOTEHELPER_DIGEST"] == "" {
		t.Fatal("the Makefile names no NOTEHELPER_DIGEST, the file the helpers' digest is written to")
	}
	if want := `-ldflags "-X ` + helpersource.DigestVar + `=$$(cat $(NOTEHELPER_DIGEST))"`; vars["NOTEHELPER_STAMP"] != want {
		t.Errorf("NOTEHELPER_STAMP is %q, want %q", vars["NOTEHELPER_STAMP"], want)
	}
	for _, name := range []string{"crewlet", "install"} {
		if !slices.ContainsFunc(strings.Split(recipes[name], "\n"), func(line string) bool {
			return strings.Contains(line, "$(NOTEHELPER_STAMP)") && strings.HasSuffix(line, " ./cmd/crewlet")
		}) {
			t.Errorf("make %s builds the engine without $(NOTEHELPER_STAMP):\n%s", name, recipes[name])
		}
	}
	for _, name := range []string{"notehelper", "install"} {
		if !strings.Contains(recipes[name], "./scripts/notehelper") ||
			!strings.Contains(recipes[name], "-digest-file $(NOTEHELPER_DIGEST)") {
			t.Errorf("make %s builds the helpers without -digest-file $(NOTEHELPER_DIGEST):\n%s", name, recipes[name])
		}
	}
}
