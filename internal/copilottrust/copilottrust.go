// Package copilottrust is the one reading and writing of the folders GitHub
// Copilot CLI trusts: `trustedFolders` in its config.json, the only place it
// reads them from (never settings.json; measured on 1.0.129). A trusted folder
// trusts everything below it.
//
// THE LIST IS SET, NEVER ADDED TO ([Kept], [Set]): a box's config.json
// outlives a run, so an entry an earlier start wrote, or a run wrote itself,
// would go on trusting a repository its seat no longer trusts (ADR-0215). Every
// start keeps the person's entries, drops what is the engine's to decide, and
// adds the checkout it starts in only where the seat trusts it now.
//
// EVERY OTHER BYTE IS KEPT, since the file holds the login too: Copilot's
// leading `//` lines, and keys nothing here knows. A file Copilot could not
// read whole is refused, never replaced.
//
// The engine and the note helper share it, so it imports nothing outside the
// standard library, and the helper's builds stay small.
package copilottrust

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Key is the config.json key Copilot reads its trusted folders from.
const Key = "trustedFolders"

// Run is what a start decides trust by: Workspace, the directory its
// checkouts sit in; Start, the checkout it starts in, "" for none; Trusted,
// whether the seat trusts Start's config as it stands; and Person, whether an
// entry above the workspace is the person's own answer, honoured, as on a
// direct box, or an earlier run's.
type Run struct {
	Workspace, Start string
	Trusted, Person  bool
}

// Kept is listed as r's start leaves it: the entries that are not the
// engine's to decide, in their order, then Start where it is trusted. Dropped
// are an entry at or below the workspace or naming Start; one above either,
// where it is no person's; and one that is no absolute path, since what it
// trusts would follow the directory Copilot starts in. Links are followed
// either way, as Copilot follows them.
func Kept(listed []string, r Run) []string {
	var kept []string
	for _, e := range listed {
		switch {
		case !filepath.IsAbs(e), within(e, r.Workspace), r.Start != "" && within(e, r.Start):
		case !r.Person && (within(r.Workspace, e) || r.Start != "" && within(r.Start, e)):
		default:
			kept = append(kept, e)
		}
	}
	if r.Start != "" && r.Trusted {
		kept = append(kept, resolved(r.Start))
	}
	return kept
}

// Trusts reports whether an entry of folders trusts dir: one naming it, or a
// folder above it.
func Trusts(folders []string, dir string) bool {
	return slices.ContainsFunc(folders, func(e string) bool { return filepath.IsAbs(e) && within(dir, e) })
}

// within reports whether p is dir or lies below it, as either is written or
// as its links resolve. Directories are compared as files too, so a spelling
// in another case on a file system that folds it is the same directory.
func within(p, dir string) bool {
	d := resolved(dir)
	info, err := os.Stat(d)
	for _, at := range []string{filepath.Clean(p), resolved(p)} {
		for {
			if at == d || at == filepath.Clean(dir) {
				return true
			}
			if err == nil {
				if other, serr := os.Stat(at); serr == nil && os.SameFile(info, other) {
					return true
				}
			}
			up := filepath.Dir(at)
			if up == at {
				break
			}
			at = up
		}
	}
	return false
}

// resolved is p with its links resolved as far as it exists, the rest as written.
func resolved(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if up := filepath.Dir(p); up != p {
		return filepath.Join(resolved(up), filepath.Base(p))
	}
	return p
}

// Folders is the folders raw, a config.json, lists. Its error follows the
// file's name in a sentence, and quotes nothing of the file but the key's own
// value.
func Folders(raw []byte) ([]string, error) {
	body := raw[len(commentLines(raw)):]
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	var config map[string]json.RawMessage
	err := json.Unmarshal(body, &config)
	if err == nil && config == nil {
		err = errors.New("it holds null")
	}
	if err != nil {
		return nil, fmt.Errorf("holds no JSON object after its comment lines (%w): fix the file, or remove it "+
			"from the box", err)
	}
	listed, ok := config[Key]
	if !ok {
		return nil, nil
	}
	var folders []string
	if err = json.Unmarshal(listed, &folders); err != nil {
		return nil, fmt.Errorf("sets %s to %s, which is not a list of folders (%w): fix the key, or remove it", Key,
			shown(listed), err)
	}
	return folders, nil
}

// shown is value as an error quotes it, cut to a line's worth.
func shown(value []byte) string {
	const most = 200
	if s := strings.ToValidUTF8(string(value), "\uFFFD"); len(s) <= most {
		return s
	}
	return strings.ToValidUTF8(string(value[:most]), "") + "…"
}

// Set is raw listing exactly folders, and false where it already does.
func Set(raw []byte, folders []string) ([]byte, bool, error) {
	listed, err := Folders(raw)
	if err != nil {
		return nil, false, err
	}
	if slices.Equal(listed, folders) {
		return raw, false, nil
	}
	if folders == nil {
		folders = []string{}
	}
	value, err := json.Marshal(folders)
	if err != nil {
		return nil, false, err
	}
	header := commentLines(raw)
	body := raw[len(header):]
	if len(bytes.TrimSpace(body)) == 0 {
		return slices.Concat(header, []byte(`{"`+Key+`":`), value, []byte("}\n")), true, nil
	}
	start, end, err := valueSpan(body)
	if err != nil {
		return nil, false, err
	}
	if start >= 0 {
		return slices.Concat(header, body[:start], value, body[end:]), true, nil
	}
	open := bytes.IndexByte(body, '{') + 1
	member := slices.Concat([]byte(`"`+Key+`":`), value)
	if bytes.TrimLeft(body[open:], " \t\r\n")[0] != '}' {
		member = append(member, ',')
	}
	return slices.Concat(header, body[:open], member, body[open:]), true, nil
}

// valueSpan is where the value of body's [Key] lies, its last occurrence as a
// JSON reader takes it, and -1, -1 where there is none.
func valueSpan(body []byte) (int, int, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	if _, err := dec.Token(); err != nil {
		return 0, 0, err
	}
	start, end := -1, -1
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return 0, 0, err
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return 0, 0, err
		}
		if name == Key {
			end = int(dec.InputOffset())
			start = end - len(value)
		}
	}
	return start, end, nil
}

// commentLines is raw's leading lines that open with `//`, each whole.
func commentLines(raw []byte) []byte {
	var out []byte
	for line := range bytes.Lines(raw) {
		if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
			break
		}
		out = append(out, line...)
	}
	return out
}
