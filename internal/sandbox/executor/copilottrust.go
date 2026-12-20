package executor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// copilotTrustedFolders is the config.json key Copilot reads a trusted
// folder from; settings.json's key of that name it never reads (measured on
// 1.0.129).
const copilotTrustedFolders = "trustedFolders"

// copilotStartDir is the directory a Copilot run starts in, which its
// config.json trusts ([copilotTrustedConfig]): the box's workspace, a fixed
// path, so one entry, whichever run of the box's home wrote it, stays.
func copilotStartDir(p Paths) string { return path.Join(p.Home, sandbox.WorkspaceSubdir) }

// copilotTrustedConfig is raw, the home's config.json (file), trusting dir,
// and false where it already does, by dir's own entry or a folder above it: a
// trusted folder trusts what lies below it, a link either way included
// (measured on 1.0.129). Only the entry is added, every other byte kept as
// written: Copilot's leading `//` lines, the login, a person's own folders and
// keys the engine does not know. A file Copilot
// could not read whole, or whose trustedFolders is no list of folders, is
// refused naming the file (and the key): Copilot would run without the login
// and state it holds.
func copilotTrustedConfig(raw []byte, file, dir string) ([]byte, bool, error) {
	header := commentLines(raw)
	body := raw[len(header):]
	entry, err := json.Marshal(dir)
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return slices.Concat(header, []byte("{\n  \""+copilotTrustedFolders+"\": [\n    "), entry, []byte("\n  ]\n}\n")),
			true, nil
	}
	var config map[string]json.RawMessage
	if err = json.Unmarshal(body, &config); err != nil || config == nil {
		return nil, false, fmt.Errorf("executor: Copilot's config %s holds no JSON object after its comment "+
			"lines (%v): fix the file, or remove it from the box", file, err)
	}
	if listed, ok := config[copilotTrustedFolders]; ok && string(bytes.TrimSpace(listed)) != "null" {
		var trusted []string
		if err = json.Unmarshal(listed, &trusted); err != nil {
			return nil, false, fmt.Errorf("executor: Copilot's config %s sets %s to %s, which is not a list of "+
				"folders (%v): fix the key, or remove it", file, copilotTrustedFolders, codexShown(listed), err)
		}
		if slices.ContainsFunc(trusted, func(t string) bool { return t != "" && copilotWithin(dir, t) }) {
			return raw, false, nil
		}
	}
	start, end, err := copilotValueSpan(body, copilotTrustedFolders)
	if err != nil {
		return nil, false, fmt.Errorf("executor: reading Copilot's config %s: %w", file, err)
	}
	if start < 0 {
		return append(header, copilotAddKey(body, copilotTrustedFolders, entry)...), true, nil
	}
	value := body[start:end]
	inside := value[1 : len(value)-1]
	if value[0] != '[' || len(bytes.TrimSpace(inside)) == 0 {
		return slices.Concat(header, body[:start], []byte("["), entry, []byte("]"), body[end:]), true, nil
	}
	sep := inside[:len(inside)-len(bytes.TrimLeft(inside, jsonSpace))]
	at := end - 1 - (len(inside) - len(bytes.TrimRight(inside, jsonSpace)))
	return slices.Concat(header, body[:at], []byte(","), sep, entry, body[at:]), true, nil
}

// copilotWithin reports whether dir is folder or lies below it.
func copilotWithin(dir, folder string) bool {
	return strings.HasPrefix(path.Clean(dir)+"/", strings.TrimSuffix(path.Clean(folder), "/")+"/")
}

// jsonSpace is the bytes JSON reads as white space.
const jsonSpace = " \t\r\n"

// copilotValueSpan is where the value of body's top-level key lies, its last
// occurrence as a JSON reader takes it, and -1, -1 where none is.
func copilotValueSpan(body []byte, key string) (int, int, error) {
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
		if name == key {
			end = int(dec.InputOffset())
			start = end - len(value)
		}
	}
	return start, end, nil
}

// copilotAddKey is body, a JSON object, with key set to a list holding only entry
// after its last member, laid out as its first member is: on a line of its
// own, indented as that one, where it is, and on the object's line otherwise,
// spaced as the object is.
func copilotAddKey(body []byte, key string, entry []byte) []byte {
	open := bytes.IndexByte(body, '{')
	rest := body[open+1:]
	sep := rest[:len(rest)-len(bytes.TrimLeft(rest, jsonSpace))]
	closing := len(bytes.TrimRight(body, jsonSpace)) - 1
	inner := bytes.TrimRight(body[:closing], jsonSpace)
	empty := len(inner) == open+1
	if empty {
		sep = []byte("\n  ")
	}
	member := slices.Concat([]byte(`"`+key+`":[`), entry, []byte("]"))
	if len(sep) > 0 {
		member = slices.Concat([]byte(`"`+key+`": [`), entry, []byte("]"))
	}
	if bytes.ContainsRune(sep, '\n') {
		member = slices.Concat([]byte(`"`+key+`": [`), sep, []byte("  "), entry, sep, []byte("]"))
	}
	if empty {
		return slices.Concat(inner, sep, member, []byte("\n"), body[closing:])
	}
	return slices.Concat(inner, []byte(","), sep, member, body[len(inner):])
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
