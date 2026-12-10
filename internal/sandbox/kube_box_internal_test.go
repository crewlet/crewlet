package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A KUBERNETES WRITE HOLDS ITS SIZE AS TEXT: a box's sh may be mksh, whose
// integers wrap at 2³¹, so a staged size compared as a number would read a file
// of 2³² + 10 bytes as one of ten. Each write's script (WriteFile's, and
// WriteStream's staging and landing) does no arithmetic and no numeric test on
// it, and a padded count of any size is the size it says and no other.
//
// Mutation: add zero to the staged size again, or compare it with -ne, and
// the scripts go red.
func TestAKubernetesWriteHoldsItsSizeAsText(t *testing.T) {
	t.Parallel()
	const abs, stage, n = "/home/user/f", "/home/user/.crewlet-write-0", int64(4294967306)
	numeric := regexp.MustCompile(`"\$\{?s\}?" -(eq|ne|gt|ge|lt|le) | -(eq|ne|gt|ge|lt|le) "\$\{?s\b`)
	for name, script := range map[string]string{"WriteFile's": kubeWriting(abs, stage, n),
		"WriteStream's staging": staging(abs, stage), "WriteStream's landing": kubeLanding(abs, stage, n)} {
		if strings.Contains(script, "$((") {
			t.Errorf("%s script does arithmetic in the box's shell:\n%s", name, script)
		}
		if cmp := numeric.FindString(script); cmp != "" {
			t.Errorf("%s script compares the staged size as a number: %s", name, cmp)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "t"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	script := `t=t; wc() { cat > /dev/null; echo '     4294967306'; }; ` + kubeStagedSize + `; ` +
		`if ` + kubeSizeIs(n) + `; then echo same; fi; if ` + kubeSizeIs(n%(1<<32)) + `; then echo wrapped; fi`
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", script)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil || string(out) != "same\n" {
		t.Errorf("a padded count of %d bytes: the box says %q (%v), want it that size and not %d", n, out, err,
			n%(1<<32))
	}
}
