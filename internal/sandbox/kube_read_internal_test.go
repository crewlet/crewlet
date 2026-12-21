package sandbox

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path"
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

	home := t.TempDir()
	file := filepath.Join(home, "f")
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
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c",
			kubeOnHost(kubeOpen(path.Join(DefaultHome, "f"), kubeSought), home))
		cmd.Stdin = strings.NewReader(tc.stdin)
		out, err := cmd.Output()
		header, read, _ := bytes.Cut(out, []byte("\n"))
		if !bytes.HasPrefix(header, []byte(kubeFile+" ")) || !bytes.Equal(read, tc.want) || (err != nil) != tc.fails {
			t.Errorf("a read %s said %q then %d bytes (%v), want its open then %d bytes, failing %t", name, header,
				len(read), err, len(tc.want), tc.fails)
		}
	}
}

// kubeOnHost is a box's script as it runs on this host with home standing for
// the box's home: its spelling moved, as kubetest moves a pod's. A box's file
// scripts reach only a path under its home ([kubeWay]).
func kubeOnHost(script, home string) string { return strings.ReplaceAll(script, DefaultHome, home) }

// A KUBERNETES READ'S IDENTITY LINE IS HELD TO ITS BOUND ([kubeHeaderMost]):
// a first line of the bound is read whole, and one a byte past it, or far past
// it, is refused, having read no more of the exec than the bound.
//
// Mutation: read the line with ReadString, or through a larger buffer, and the
// line past the bound is read on.
func TestAKubernetesReadsIdentityLineIsHeldToItsBound(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		line    int
		refused bool
	}{
		"at the bound":     {line: kubeHeaderMost},
		"a byte past it":   {line: kubeHeaderMost + 1, refused: true},
		"far past the end": {line: 1 << 20, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			line := kubeFile + " " + strings.Repeat("9", tc.line-len(kubeFile)-2) + "\n"
			out := &readCount{r: strings.NewReader(line + "the file's bytes")}
			got, err := kubeHeader(kubeHeaderReader(out), "b", "/home/user/f")
			var long *kubeHeaderLongError
			switch {
			case tc.refused && !errors.As(err, &long):
				t.Errorf("a first line of %d bytes was answered %d bytes (%v), want it refused", tc.line, len(got), err)
			case !tc.refused && (err != nil || got != line):
				t.Errorf("a first line of %d bytes was answered %d bytes (%v), want it whole", tc.line, len(got), err)
			}
			if out.n > kubeHeaderMost {
				t.Errorf("the line's read took %d bytes of the exec, past the %d bound", out.n, kubeHeaderMost)
			}
		})
	}
}

// readCount is r, counting the bytes read from it.
type readCount struct {
	r io.Reader
	n int
}

func (c *readCount) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}
