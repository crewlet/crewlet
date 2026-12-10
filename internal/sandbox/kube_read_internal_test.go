package sandbox

import (
	"bytes"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A KUBERNETES READ SIZES NOTHING IN THE BOX: a box's sh may be mksh, whose
// integers wrap at 2³¹, so no read's script (the three the engine sizes, and
// OpenFile's) does arithmetic or a numeric test. The engine hands the read
// its blocks as two numbers of digits alone, refusing a range that has none,
// and a read whose stdin closes with no line reads nothing and fails, so a
// read the engine let go ends.
//
// Mutation: work the tail's skip out in the box (`skip=$((s / B))`) or test
// a size there, and the scripts go red; write a negative bound, and the seek
// line does; read on where no line came, and the read let go streams its file.
func TestAKubernetesReadSizesNothingInTheBox(t *testing.T) {
	t.Parallel()
	numeric := regexp.MustCompile(`\$\(\(|-(eq|ne|gt|ge|lt|le)\b`)
	for name, script := range map[string]string{"a sought read's": kubeOpen("/home/user/f", kubeSought),
		"OpenFile's": kubeOpen("/home/user/f", "cat <&3")} {
		if found := numeric.FindString(script); found != "" {
			t.Errorf("%s script sizes in the box's shell (%s):\n%s", name, found, script)
		}
	}

	lineOf := regexp.MustCompile(`^[0-9]+ [0-9]+\n$`)
	for _, tc := range []struct {
		from, most int64
		want       string
	}{
		{0, 0, "0 0\n"}, {0, 1, "0 1\n"}, {kubeBlock - 1, 2, "0 2\n"}, {kubeBlock + 5, 10, "1 1\n"},
		{1 << 40, 3 * kubeBlock, "16777216 3\n"}, {math.MaxInt64, 0, "140737488355327 1\n"},
		{-1, 10, ""}, {-kubeBlock, 10, ""}, {0, -1, ""}, {kubeBlock - 1, math.MaxInt64, ""},
	} {
		line, err := kubeSeekLine(tc.from, tc.most)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("a read of %d bytes from %d is handed %q, want it refused", tc.most, tc.from, line)
		case tc.want != "" && (err != nil || line != tc.want || !lineOf.MatchString(line)):
			t.Errorf("a read of %d bytes from %d is handed %q (%v), want %q", tc.most, tc.from, line, err, tc.want)
		}
	}

	file := filepath.Join(t.TempDir(), "f")
	content := make([]byte, 2*kubeBlock+5)
	for i := range content {
		content[i] = byte(i % 251)
	}
	if err := os.WriteFile(file, content, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		stdin string
		want  []byte
		fails bool
	}{
		"handed its blocks": {stdin: "1 1\n", want: content[kubeBlock : 2*kubeBlock]},
		"let go":            {fails: true},
	} {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", kubeOpen(file, kubeSought))
		cmd.Stdin = strings.NewReader(tc.stdin)
		out, err := cmd.Output()
		header, read, _ := bytes.Cut(out, []byte("\n"))
		if !bytes.HasPrefix(header, []byte(kubeFile+" ")) || !bytes.Equal(read, tc.want) || (err != nil) != tc.fails {
			t.Errorf("a read %s said %q then %d bytes (%v), want its open then %d bytes, failing %t", name, header,
				len(read), err, len(tc.want), tc.fails)
		}
	}
}
