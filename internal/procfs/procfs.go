// Package procfs reads what Linux's /proc says of a process: the mounts this one
// sees ([Mounts]), and the control groups it or another is in ([Groups],
// [GroupsOf]), which may hold it to less than its machine's memory or CPU
// ([Least]) and count what is used of both in them ([Group.CPUTime],
// [Group.Held]).
//
// Each reads under a root, "/" in production and a fixture tree in a test, so
// it compiles and is tested on every platform and is asked on Linux alone.
// Control groups are read on BOTH hierarchies, since a host on v1 shows a
// container's limit nowhere else.
package procfs

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// Mount is one mount this process sees.
type Mount struct {
	// Dev is the filesystem's device number, `major:minor`.
	Dev string
	// Root is the directory of the filesystem that Point shows.
	Root, Point string
	// Type is the filesystem's, Source what it is mounted from (a device's
	// path, for a disk's) and Super its own options.
	Type, Source, Super string
}

// Mounts is every mount /proc/self/mountinfo lists, in its order, where a later
// one covers an earlier at the same point. None where the kernel keeps no such
// file.
func Mounts(root fs.FS) ([]Mount, error) {
	data, err := fs.ReadFile(root, "proc/self/mountinfo")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading /proc/self/mountinfo: %w", err)
	}
	var out []Mount
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" {
			continue
		}
		// id parent major:minor root point options [optional...] - type source super,
		// ONE SPACE BETWEEN TWO: a mount made from nothing has an empty source.
		fields := strings.Split(line, " ")
		sep := slices.Index(fields, "-")
		if sep < 6 || len(fields) < sep+4 {
			return nil, fmt.Errorf("/proc/self/mountinfo's line %q is not a mount", line)
		}
		out = append(out, Mount{Dev: fields[2], Root: unescape(fields[3]), Point: unescape(fields[4]),
			Type: fields[sep+1], Source: unescape(fields[sep+2]), Super: fields[sep+3]})
	}
	return out, nil
}

// unescape undoes the kernel's escaping of a path in mountinfo: a space, a tab,
// a newline and a backslash each written as a backslash and three octal digits.
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }

// Under is dir's path below point ("/" for point itself), and whether dir is
// point or below it.
func Under(dir, point string) (string, bool) {
	dir, point = path.Clean(dir), path.Clean(point)
	switch {
	case point == "/":
		return dir, true
	case dir == point:
		return "/", true
	case strings.HasPrefix(dir, point+"/"):
		return dir[len(point):], true
	}
	return "", false
}
