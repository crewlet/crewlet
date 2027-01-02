package speech

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/nativelib"
)

// Prepare writes what every language needs and the packs of codes into dir, as `dictation.recognizer_dir` and
// [BesideBinary] are read. A file that is there and matches its pin is left as it is. progress hears the bytes
// read of those still to fetch.
func Prepare(ctx context.Context, dir string, codes []string, progress func(done, total int64)) error {
	files := Pinned.Common()
	for _, code := range codes {
		p, ok := Pinned.PackOf(code)
		if !ok {
			return fmt.Errorf("speech: no pack recognises %q; the languages are %s", code, strings.Join(Pinned.Codes(), ", "))
		}
		if !slices.Contains(files, p.File) {
			files = append(files, p.File)
		}
	}
	var total int64
	files = slices.DeleteFunc(files, func(f File) bool {
		return nativelib.Verify(dir, []nativelib.File{{Path: f.Name, SHA256: f.SHA256}}) == nil
	})
	for _, f := range files {
		total += f.Size
	}
	var done int64
	client := httpx.Guarded(0)
	for _, f := range files {
		if _, err := fetch(ctx, client, f, dir, func(n int) { done += int64(n); progress(done, total) }); err != nil {
			return fmt.Errorf("speech: %w", err)
		}
	}
	return nil
}
