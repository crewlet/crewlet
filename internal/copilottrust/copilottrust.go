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
// A FILE NOT KNOWN TO BE THE BOX'S OWN IS EDITED, NEVER SET ([Decide], [Edit]):
// a box's home may link its config.json, or the directory it stands in, to one
// a person's Copilot and other boxes read too. There an entry outside the
// workspace is somebody else's answer and stays as written, one at or below it
// is the engine's as anywhere, and the one entry a start adds its run's end takes
// out. An entry that stays may trust what the seat does not, so the run then
// starts elsewhere, or not at all ([Decision]).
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
// workspace is their answer; in any other box it is an earlier run's. Shared is
// a file not known to lie in the box's own home, whose entries outside the
// workspace are somebody else's in every box.
type Run struct {
	Workspace, Start        string
	Trusted, Person, Shared bool
}

// Decision is what a start makes of the listed folders ([Decide]): Folders, those
// it leaves; Dropped, those it takes out; and, of a [Run.Shared] file alone, each
// "" for none, Added, the one it puts in, which its run's end takes out; Untrusted,
// an entry left that trusts Start where the seat does not, so the run starts in
// the workspace; and Above, one that trusts the workspace itself in a box that is
// no person's, so nothing there may hold what Copilot loads by it ([Refusal]).
// Own are the entries by which a trusted Start is trusted that are the engine's to
// take out again during the run, none where somebody's own entry trusts it.
type Decision struct {
	Folders, Dropped        []string
	Added, Untrusted, Above string
	Own                     []string
}

// Decide is what r's start makes of listed: [Kept] of a file that is the box's
// own. Of any other, an entry at or below the workspace goes, but one naming a
// trusted Start, and every other stays, one that is no absolute path too, which
// Copilot trusts nothing by (measured on 1.0.129). ON A DIRECT BOX AN ENTRY ABOVE
// THE START IS THE PERSON'S ANSWER for it, so only one naming the folder a
// linked start leads to, or one below that, counts as Untrusted there.
func Decide(listed []string, r Run) Decision {
	if !r.Shared {
		d := Decision{Folders: Kept(listed, r)}
		if r.Start != "" && r.Trusted {
			d.Own = []string{Entry(r.Start)}
		}
		return d
	}
	var d Decision
	for _, e := range listed {
		names := r.Start != "" && r.Trusted && within(e, r.Start) && Trusts([]string{e}, r.Start)
		if filepath.IsAbs(e) && within(e, r.Workspace) && !names {
			d.Dropped = append(d.Dropped, e)
			continue
		}
		d.Folders = append(d.Folders, e)
		if !filepath.IsAbs(e) {
			continue
		}
		if names && within(e, r.Workspace) {
			d.Own = append(d.Own, e)
		}
		if d.Above == "" && !r.Person && Trusts([]string{e}, r.Workspace) {
			d.Above = e
		}
		if d.Untrusted == "" && r.Start != "" && !r.Trusted &&
			(r.Person && within(e, r.Start) || !r.Person && Trusts([]string{e}, r.Start)) {
			d.Untrusted = e
		}
	}
	if r.Start != "" && r.Trusted && !Trusts(d.Folders, r.Start) {
		d.Added = Entry(r.Start)
		d.Folders = append(d.Folders, d.Added)
	}
	// WHAT A LATER LOOK OF THE RUN PUTS BACK is Start's own spelling.
	if e := Entry(r.Start); d.Added != "" || len(d.Own) > 0 && !slices.Contains(listed, e) {
		d.Own = append(d.Own, e)
	}
	return d
}

// Refusal is why a run does not start whose config.json, at file, holds entry,
// a [Decision.Above], while its workspace holds the config roots held, which
// Copilot loads by it alone and no seat trusted.
func Refusal(file, entry, workspace string, held []string) error {
	return fmt.Errorf("%s trusts the folder %s, so Copilot would load the config that %s itself holds (%s), which no "+
		"seat trusted: take that folder out of %s there, or remove that config from the workspace, and launch again",
		file, entry, workspace, strings.Join(held, ", "), Key)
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
		kept = append(kept, Entry(r.Start))
	}
	return kept
}

// Entry is the entry a start puts in for the checkout dir: where its links lead.
func Entry(dir string) string { return resolved(dir) }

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

// Edit is raw with every entry drop names taken out and add ("" for none) put at
// the end of the last list, every other byte as it stands, the order, spelling
// and layout of the entries left among them; false where nothing changes. What
// it added it takes out again byte for byte, but for a key that was not there.
func Edit(raw []byte, drop []string, add string) ([]byte, bool, error) {
	header := commentLines(raw)
	body := raw[len(header):]
	lists, err := listsOf(body)
	if err != nil {
		return nil, false, err
	}
	if len(lists) == 0 {
		if add == "" {
			return raw, false, nil
		}
		return Set(raw, []string{add})
	}
	out, at := slices.Clone(header), 0
	for i, l := range lists {
		here := ""
		if i == len(lists)-1 {
			here = add
		}
		var value []byte
		if value, err = edited(body[l.start:l.end], l.folders, drop, here); err != nil {
			return nil, false, err
		}
		out = append(append(out, body[at:l.start]...), value...)
		at = l.end
	}
	out = append(out, body[at:]...)
	return out, !bytes.Equal(out, raw), nil
}

// edited is value, a list of folders as written, without the entries drop names
// and with add after the last, set apart as the last is from the one before.
func edited(value []byte, folders, drop []string, add string) ([]byte, error) {
	for i := len(folders) - 1; i >= 0; i-- {
		if !slices.Contains(drop, folders[i]) {
			continue
		}
		at, err := spans(value)
		if err != nil {
			return nil, err
		}
		from, to := at[i][0], at[i][1]
		switch {
		case i+1 < len(at):
			to = at[i+1][0]
		case i > 0:
			from = at[i-1][1]
		}
		value = slices.Concat(value[:from], value[to:])
	}
	if add == "" {
		return value, nil
	}
	entry, err := json.Marshal(add)
	if err != nil {
		return nil, err
	}
	open := bytes.IndexByte(value, '[')
	if open < 0 { // null
		return slices.Concat([]byte("["), entry, []byte("]")), nil
	}
	at, err := spans(value)
	if err != nil {
		return nil, err
	}
	if len(at) == 0 {
		return slices.Concat(value[:open+1], entry, value[open+1:]), nil
	}
	last := at[len(at)-1]
	before := value[:last[0]]
	gap := before[len(bytes.TrimRight(before, " \t\r\n")):]
	return slices.Concat(value[:last[1]], []byte(","), gap, entry, value[last[1]:]), nil
}

// spans is where each entry of value, a JSON list, starts and ends in it.
func spans(value []byte) ([][2]int, error) {
	dec := json.NewDecoder(bytes.NewReader(value))
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var at [][2]int
	for dec.More() {
		var entry json.RawMessage
		if err := dec.Decode(&entry); err != nil {
			return nil, err
		}
		end := int(dec.InputOffset())
		at = append(at, [2]int{end - len(entry), end})
	}
	return at, nil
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
