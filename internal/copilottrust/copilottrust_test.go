package copilottrust

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// EVERY START SETS THE ENTRIES IT DECIDES TO WHAT THE SEAT TRUSTS NOW: one an
// earlier start or a run left goes, whichever checkout it names and however it
// spells it. The person's own stay on a box that is theirs, and on any other
// nothing does.
//
// Mutations, each red: only ever add the start's entry; compare an entry as
// written alone; take a `..` after a link one way alone; keep one that is no
// absolute path; drop the person's; keep an entry in another box.
func TestAStartKeepsOnlyTheEntriesItsSeatTrustsNow(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, away := filepath.Join(root, "home"), filepath.Join(root, "away")
	work := filepath.Join(home, "workspace")
	app, lib, linked := filepath.Join(work, "app"), filepath.Join(work, "lib"), filepath.Join(work, "linked")
	for _, dir := range []string{app, lib, filepath.Join(away, "repo")} {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := func(to, at string) string {
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	toApp, toHome := link(app, filepath.Join(away, "to-app")), link(home, filepath.Join(away, "to-home"))
	link(filepath.Join(away, "repo"), linked)
	below, out := link(lib, filepath.Join(away, "below")), link(filepath.Join(away, "repo"), filepath.Join(work, "out"))
	other := filepath.Join(away, "other")
	for _, tc := range []struct {
		name   string
		listed []string
		run    Run
		want   []string
	}{
		{"a trusted start", nil, Run{Start: app, Trusted: true}, []string{app}},
		{"a trusted start already listed", []string{app}, Run{Start: app, Trusted: true}, []string{app}},
		{"a trust withdrawn", []string{app}, Run{Start: app}, nil},
		{"another first checkout", []string{app}, Run{Start: lib, Trusted: true}, []string{lib}},
		{"no checkout", []string{app, work}, Run{}, nil},
		{"the workspace whole", []string{work}, Run{Start: app}, nil},
		{"below the start", []string{app + "/sub"}, Run{Start: app}, nil},
		{"a link to the start", []string{toApp}, Run{Start: app}, nil},
		{"a trailing slash and a step up", []string{app + "/", work + "/../workspace/app"}, Run{Start: app}, nil},
		{"a step up from where a link leads", []string{below + "/../app"}, Run{Start: app}, nil},
		{"a step up past a link's own name", []string{out + "/../app"}, Run{Start: app}, nil},
		{"a step up elsewhere", []string{away + "/other/../mine"}, Run{Start: app}, []string{away + "/other/../mine"}},
		{"no absolute path", []string{".", "app", "~", ""}, Run{Start: app}, nil},
		{"the home", []string{home, toHome}, Run{Start: app}, []string{home, toHome}},
		{"an unrelated folder", []string{other, app}, Run{Start: app}, []string{other}},
		{"a name the start's opens", []string{filepath.Join(away, "repo-old")}, Run{Start: linked},
			[]string{filepath.Join(away, "repo-old")}},
		{"a start that is a link, its trust withdrawn", []string{filepath.Join(away, "repo")}, Run{Start: linked}, nil},
		{"a start that is a link, trusted", nil, Run{Start: linked, Trusted: true}, []string{filepath.Join(away, "repo")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run.Workspace, tc.run.Person = work, true
			if got := Kept(tc.listed, tc.run); !slices.Equal(got, tc.want) {
				t.Errorf("a start keeps %q of %q, want %q", got, tc.listed, tc.want)
			}
			// IN ANY OTHER BOX, the trusted start alone, whatever is listed.
			tc.run.Person, tc.want = false, nil
			if tc.run.Trusted {
				tc.want = []string{resolved(tc.run.Start)}
			}
			listed := append([]string{home, "/", toHome, other, out + "/../../user"}, tc.listed...)
			if got := Kept(listed, tc.run); !slices.Equal(got, tc.want) {
				t.Errorf("in a box that is no person's a start keeps %q of %q, want %q", got, listed, tc.want)
			}
		})
	}
}

// AN ENTRY TRUSTS WHAT COPILOT TRUSTS BY IT: the folder it names and those below
// it, a `..` after a link stepping up from where the link leads.
//
// Mutation: read the entry as written too, and this is red.
func TestAnEntryTrustsTheFoldersCopilotReadsItAs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	app, away := filepath.Join(root, "workspace", "app"), filepath.Join(root, "away")
	for _, dir := range []string{app, filepath.Join(away, "repo")} {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	in, out := filepath.Join(away, "in"), filepath.Join(root, "workspace", "out")
	for at, to := range map[string]string{in: app, out: filepath.Join(away, "repo")} {
		if err = os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	for entry, want := range map[string]bool{app: true, root: true, in: true, in + "/..": true, out + "/..": false,
		away: false, app + "-old": false, "workspace": false} {
		if got := Trusts([]string{entry}, app); got != want {
			t.Errorf("the entry %s trusts %s: %t, want %t", entry, app, got, want)
		}
	}
}

// THE LIST ALONE CHANGES: the login, Copilot's own comment lines and every key
// nothing here knows stay byte for byte, whatever the file's layout, and a
// list already right is not written.
//
// Mutations, each red: re-encode the file; set the first of a key written
// twice; read one spelling of the key alone; report a change where there is
// none; end a comment line at a line feed alone, or at each half of a CRLF.
func TestSettingTheTrustedFoldersKeepsEveryOtherByte(t *testing.T) {
	const comments = "// User settings belong in settings.json.\n// This file is managed automatically.\n"
	for _, tc := range []struct {
		name, raw string
		set       []string
		want      string
	}{
		{"no file", "", []string{"/w/app"}, `{"trustedFolders":["/w/app"]}` + "\n"},
		{"comments alone", comments, []string{"/w/app"}, comments + `{"trustedFolders":["/w/app"]}` + "\n"},
		{"a comment line with no end", "// managed", []string{"/w/app"}, "// managed\n" + `{"trustedFolders":["/w/app"]}` + "\n"},
		{"a comment line a carriage return ends", "// managed\r" + `{"trustedFolders":["/w/app"]}`, nil,
			"// managed\r" + `{"trustedFolders":[]}`},
		{"comment lines ended as on Windows", "// a\r\n// b\r\n" + `{"trustedFolders":["/w/app"]}`, nil,
			"// a\r\n// b\r\n" + `{"trustedFolders":[]}`},
		{"no key", comments + "{\n  \"copilotTokens\": {\"h\": \"t<&>\"}\n}\n", []string{"/w/app"},
			comments + "{\"trustedFolders\":[\"/w/app\"],\n  \"copilotTokens\": {\"h\": \"t<&>\"}\n}\n"},
		{"an empty object", "{ }", []string{"/w/app"}, `{"trustedFolders":["/w/app"] }`},
		{"another list", "{\"a\": 1.0, \"trustedFolders\": [\n \"/w/app\",\n \"/x\"\n], \"b\": 1e3}", []string{"/x"},
			`{"a": 1.0, "trustedFolders": ["/x"], "b": 1e3}`},
		{"none left", `{"trustedFolders":["/w/app"]}`, nil, `{"trustedFolders":[]}`},
		{"a null", `{"trustedFolders":null}`, []string{"/x"}, `{"trustedFolders":["/x"]}`},
		{"the key twice", `{"trustedFolders":[],"trustedFolders":["/w/app"]}`, nil,
			`{"trustedFolders":[],"trustedFolders":[]}`},
		{"the key twice, the first listing more", `{"trustedFolders":["/w/app"],"trustedFolders":[]}`, nil,
			`{"trustedFolders":[],"trustedFolders":[]}`},
		{"another spelling", `{"trusted_folders":["/w/app"],"a":1}`, nil, `{"trusted_folders":[],"a":1}`},
		{"every spelling", `{"TrustedFolders":["/w/app","/x"],"trusted_folders":["/w"],"trustedFolders":["/x"]}`,
			[]string{"/x"}, `{"TrustedFolders":["/x"],"trusted_folders":["/x"],"trustedFolders":["/x"]}`},
		{"already so", `{"trustedFolders" : [ "/x" ]}`, []string{"/x"}, ""},
		{"none, and none asked", `{"a":1}`, nil, ""},
		{"no file, and none asked", "", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, changed, err := Set([]byte(tc.raw), tc.set)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if want == "" {
				want = tc.raw
			}
			if string(got) != want || changed != (tc.want != "") {
				t.Errorf("setting %q answers %q, changed %t; want %q", tc.set, got, changed, want)
			}
			if listed, err := Folders(got); err != nil || !slices.Equal(listed, tc.set) {
				t.Errorf("what was written lists %q (%v), want %q", listed, err, tc.set)
			}
		})
	}
}

// A FILE COPILOT COULD NOT READ WHOLE IS REFUSED, saying what to fix and never
// a byte of the login it holds.
//
// Mutations, each red: replace a file that does not parse; read a list holding
// something else as the folders it does hold; quote the file.
func TestAConfigCopilotCouldNotReadIsRefused(t *testing.T) {
	for name, raw := range map[string]string{
		"cut short":          `{"copilotTokens":{"h":"sk-secret"},"trusted`,
		"no object":          `["sk-secret"]`,
		"null":               `null`,
		"a string":           `{"copilotTokens":"sk-secret","trustedFolders":"/w/app"}`,
		"another spelling":   `{"copilotTokens":"sk-secret","trusted_folders":"/w/app"}`,
		"a list with others": `{"copilotTokens":"sk-secret","trustedFolders":[1,"/w/app"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			got, _, err := Set([]byte(raw), nil)
			if err == nil {
				t.Fatalf("a config Copilot could not read is written as %q", got)
			}
			if !strings.Contains(err.Error(), "fix the") || strings.Contains(err.Error(), "sk-secret") {
				t.Errorf("the refusal %q names no fix, or quotes the login", err)
			}
		})
	}
	// WHOLE OR NOT AT ALL: one of the bound is read, one past it refused by its size.
	file := filepath.Join(t.TempDir(), "config.json")
	for _, size := range []int{MaxBytes, MaxBytes + 1, MaxBytes + 4096} {
		body := `{"copilotTokens":"sk-secret","trustedFolders":["/w/app"]}`
		body = body[:1] + strings.Repeat(" ", size-len(body)) + body[1:]
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := Read(f)
		_ = f.Close()
		if size == MaxBytes {
			if folders, ferr := Folders(raw); err != nil || ferr != nil || !slices.Equal(folders, []string{"/w/app"}) {
				t.Errorf("a config of the bound lists %q (%v, %v)", folders, err, ferr)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), strconv.Itoa(size)) || strings.Contains(err.Error(), "remove") {
			t.Errorf("a config of %d bytes answers %v, want it refused by its size, never told to remove it", size, err)
		}
		if _, err = Folders([]byte(body)); err == nil {
			t.Errorf("the folders of a config of %d bytes were read", size)
		}
	}
	long, _ := json.Marshal(map[string]string{Key: strings.Repeat("é", 4000)})
	if _, err := Folders(long); err == nil || len(err.Error()) > 1000 {
		t.Errorf("a long value is refused in %d bytes", len(err.Error()))
	}
}
