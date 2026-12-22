// Package copilottrust is the one reading and writing of the folders GitHub
// Copilot CLI trusts: `trustedFolders` in its config.json, the only place it
// reads them from (never settings.json; measured on 1.0.129), under any
// spelling Copilot takes for that name ([isKey]). A trusted folder trusts
// everything below it.
//
// THE LIST IS SET, NEVER ADDED TO ([Kept], [Set]): a box's config.json
// outlives a run, so an entry an earlier start wrote, or a run wrote itself,
// would go on trusting a repository its seat no longer trusts (ADR-0215). Every
// start lists the checkout it starts in only where the seat trusts it now, and
// beside it, on a direct box alone, the person's own entries.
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
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Key is the config.json key Copilot reads its trusted folders from.
const Key = "trustedFolders"

// MaxBytes is the most bytes of a config.json read: the bound of any login file
// (hostbox.MaxCredentialBytes, held equal by the executor's tests), far past
// the few kilobytes Copilot keeps in one.
const MaxBytes = 1 << 20

// Run is what a start decides trust by: Workspace, the directory its
// checkouts sit in; Start, the checkout it starts in, "" for none; Trusted,
// whether the seat trusts Start's config as it stands; and Person, whether the
// file is a person's own, a direct box's, so that what it lists outside the
// workspace is their answer; in any other box it is an earlier run's.
type Run struct {
	Workspace, Start string
	Trusted, Person  bool
}

// Kept is listed as r's start leaves it: the person's entries that are not the
// engine's to decide, in their order, then Start where it is trusted. NO ENTRY
// STAYS IN A BOX THAT IS NO PERSON'S: Copilot starts in the workspace or below
// it, so one elsewhere gives a run nothing, and none there is anybody's answer.
// Of a person's, dropped are an entry at or below the workspace or naming
// Start, whichever way a `..` after a link in it is taken ([within]), and one
// that is no absolute path, since what it trusts would follow the directory
// Copilot starts in.
func Kept(listed []string, r Run) []string {
	var kept []string
	for _, e := range listed {
		if r.Person && filepath.IsAbs(e) && !within(e, r.Workspace) && (r.Start == "" || !within(e, r.Start)) {
			kept = append(kept, e)
		}
	}
	if r.Start != "" && r.Trusted {
		kept = append(kept, resolved(r.Start))
	}
	return kept
}

// Trusts reports whether an entry of folders trusts dir: one naming it, or a
// folder above it, a `..` after a link in it stepping up from where the link
// leads, the one way Copilot takes it (measured on 1.0.129).
func Trusts(folders []string, dir string) bool {
	return slices.ContainsFunc(folders, func(e string) bool { return filepath.IsAbs(e) && within(dir, resolved(e)) })
}

// within reports whether p is dir or lies below it, as either is written or
// as its links resolve, a `..` in p dropping the name before it as written or
// stepping up from where that name leads. Directories are compared as files too,
// so a spelling in another case on a file system that folds it is the same one.
func within(p, dir string) bool {
	d := resolved(dir)
	info, err := os.Stat(d)
	for _, at := range []string{filepath.Clean(p), resolved(filepath.Clean(p)), resolved(p)} {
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

// maxLinks is the most links [resolved] follows, the kernel's own bound (path_resolution(7)).
const maxLinks = 40

// resolved is the absolute path p with its links resolved as the kernel does,
// each followed before a `..` after it steps up, as far as p exists, the rest
// as written.
func resolved(p string) string {
	at, pending, links := "/", strings.Split(p, "/"), 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		target, err := os.Readlink(next)
		if err != nil || links == maxLinks {
			at = next
			continue
		}
		links++
		if filepath.IsAbs(target) {
			at = "/"
		}
		pending = slices.Concat(strings.Split(target, "/"), pending)
	}
	return at
}

// Folders is the folders raw, a config.json, lists, under every spelling of
// the key ([isKey]), each spelling's last value as a JSON reader takes it. Its
// error follows the file's name in a sentence, and quotes nothing of the file
// but the key's own value.
func Folders(raw []byte) ([]string, error) {
	if len(raw) > MaxBytes {
		return nil, tooLong(int64(len(raw)))
	}
	lists, err := listsOf(raw[len(commentLines(raw)):])
	if err != nil {
		return nil, err
	}
	var folders []string
	for i, l := range lists {
		if slices.ContainsFunc(lists[i+1:], func(later list) bool { return later.name == l.name }) {
			continue
		}
		for _, e := range l.folders {
			if !slices.Contains(folders, e) {
				folders = append(folders, e)
			}
		}
	}
	return folders, nil
}

// tooLong refuses a config.json of size bytes, which is never read in part: what
// lies past the part read would trust folders all the same.
func tooLong(size int64) error {
	return fmt.Errorf("is %d bytes, more than the %d a login file is read to: it is Copilot's own file, holding its "+
		"sign-in, so take out what Copilot did not write there", size, MaxBytes)
}

// Read is the config.json in file whole, refused past [MaxBytes] as [Folders]
// refuses one; its error follows the file's name in a sentence.
func Read(file *os.File) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("could not be read: %w", err)
	}
	if len(raw) <= MaxBytes {
		return raw, nil
	}
	size := int64(len(raw))
	if info, serr := file.Stat(); serr == nil {
		size = max(size, info.Size())
	}
	return nil, tooLong(size)
}

// list is one member of a config.json that lists trusted folders: its name as
// written, its folders, and where its value lies in the object's bytes.
type list struct {
	name       string
	folders    []string
	start, end int
}

// isKey reports whether Copilot reads a member called name as [Key]: it takes
// `trusted_folders` and `TrustedFolders` for it too (measured on 1.0.129), so
// every spelling differing in case and separators alone is one.
func isKey(name string) bool {
	return strings.EqualFold(strings.NewReplacer("_", "", "-", "").Replace(name), Key)
}

// listsOf is every member of body, a config.json past its comment lines, that
// lists trusted folders, in order, a repeated one included.
func listsOf(body []byte) ([]list, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil
	}
	var config map[string]json.RawMessage
	err := json.Unmarshal(body, &config)
	if err == nil && config == nil {
		err = errors.New("it holds null")
	}
	if err != nil {
		return nil, fmt.Errorf("holds no JSON object after its comment lines (%w): fix the file, which holds "+
			"Copilot's sign-in", err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if _, err = dec.Token(); err != nil {
		return nil, err
	}
	var lists []list
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var value json.RawMessage
		if err = dec.Decode(&value); err != nil {
			return nil, err
		}
		name, _ := token.(string)
		if !isKey(name) {
			continue
		}
		l := list{name: name, end: int(dec.InputOffset())}
		l.start = l.end - len(value)
		if err = json.Unmarshal(value, &l.folders); err != nil {
			return nil, fmt.Errorf("sets %s to %s, which is not a list of folders (%w): fix the key, or remove it",
				name, shown(value), err)
		}
		lists = append(lists, l)
	}
	return lists, nil
}

// shown is value as an error quotes it, cut to a line's worth.
func shown(value []byte) string {
	const most = 200
	if s := strings.ToValidUTF8(string(value), "\uFFFD"); len(s) <= most {
		return s
	}
	return strings.ToValidUTF8(string(value[:most]), "") + "…"
}

// Set is raw listing exactly folders wherever it lists any, under every
// spelling of the key, and false where it already does.
func Set(raw []byte, folders []string) ([]byte, bool, error) {
	header := commentLines(raw)
	body := raw[len(header):]
	lists, err := listsOf(body)
	if err != nil {
		return nil, false, err
	}
	value := []byte("[]")
	if len(folders) > 0 {
		if value, err = json.Marshal(folders); err != nil {
			return nil, false, err
		}
	}
	if len(lists) == 0 {
		if len(folders) == 0 {
			return raw, false, nil
		}
		member := slices.Concat([]byte(`"`+Key+`":`), value)
		if len(bytes.TrimSpace(body)) == 0 {
			// A LAST COMMENT LINE WITH NO END would take the object into itself.
			if len(header) > 0 && !bytes.HasSuffix(header, []byte("\n")) {
				header = append(header, '\n')
			}
			return slices.Concat(header, []byte("{"), member, []byte("}\n")), true, nil
		}
		open := bytes.IndexByte(body, '{') + 1
		if bytes.TrimLeft(body[open:], " \t\r\n")[0] != '}' {
			member = append(member, ',')
		}
		return slices.Concat(header, body[:open], member, body[open:]), true, nil
	}
	out, at, changed := slices.Clone(header), 0, false
	for _, l := range lists {
		if !slices.Equal(l.folders, folders) {
			out = append(append(out, body[at:l.start]...), value...)
			at, changed = l.end, true
		}
	}
	return append(out, body[at:]...), changed, nil
}

// commentLines is raw's leading lines that open with `//`, each whole. A LONE
// CARRIAGE RETURN ENDS ONE TOO, as it does for Copilot (measured on 1.0.129):
// what follows it is read, not part of the comment.
func commentLines(raw []byte) []byte {
	at := 0
	for {
		line := raw[at:]
		if i := bytes.IndexAny(line, "\r\n"); i >= 0 {
			end := i + 1
			if bytes.HasPrefix(line[i:], []byte("\r\n")) {
				end++
			}
			line = line[:end]
		}
		if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
			return slices.Clone(raw[:at])
		}
		at += len(line)
	}
}
