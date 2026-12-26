package copilottrust

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

// IN A FILE THAT IS NOT THE BOX'S OWN A START DECIDES ITS WORKSPACE'S ENTRIES
// ALONE: whatever else is listed stays, in its order, and where it trusts the
// start or the workspace the start is told, by Copilot's own reading in a box that
// is no person's, and on a direct box only where it names the start's own folder.
//
// Mutations, each red: drop an entry elsewhere, or one that is no absolute path;
// keep one below the workspace; add a start an entry trusts; add one the seat does
// not trust; read a direct box as any other, or the other way round; count an entry
// outside the workspace as the engine's own, or leave out one spelled otherwise.
func TestAStartEditsOnlyItsWorkspacesEntriesOfAFileNotItsOwn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, repo := filepath.Join(root, "home"), filepath.Join(root, "away", "repo")
	work := filepath.Join(home, "workspace")
	app, linked := filepath.Join(work, "app"), filepath.Join(work, "linked")
	for _, dir := range []string{app, repo} {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink(repo, linked); err != nil {
		t.Fatal(err)
	}
	above := filepath.Dir(repo)
	for _, tc := range []struct {
		name   string
		listed []string
		run    Run
		other  Decision // in a box that is no person's
		direct Decision
	}{
		{"no checkout", []string{"/srv/a", app, "rel"}, Run{}, Decision{Folders: []string{"/srv/a", "rel"}, Dropped: []string{app}},
			Decision{Folders: []string{"/srv/a", "rel"}, Dropped: []string{app}}},
		{"a trusted start", []string{"/srv/a", work}, Run{Start: app, Trusted: true},
			Decision{Folders: []string{"/srv/a", app}, Dropped: []string{work}, Added: app, Own: []string{app}},
			Decision{Folders: []string{"/srv/a", app}, Dropped: []string{work}, Added: app, Own: []string{app}}},
		{"one listed first", []string{app, "/srv/a", app + "/sub"}, Run{Start: app, Trusted: true},
			Decision{Folders: []string{app, "/srv/a"}, Dropped: []string{app + "/sub"}, Own: []string{app}},
			Decision{Folders: []string{app, "/srv/a"}, Dropped: []string{app + "/sub"}, Own: []string{app}}},
		{"one listed by another spelling", []string{app + "/../app"}, Run{Start: app, Trusted: true},
			Decision{Folders: []string{app + "/../app"}, Own: []string{app + "/../app", app}},
			Decision{Folders: []string{app + "/../app"}, Own: []string{app + "/../app", app}}},
		{"the home, a start not trusted", []string{home}, Run{Start: app},
			Decision{Folders: []string{home}, Untrusted: home, Above: home}, Decision{Folders: []string{home}}},
		{"the home, a start trusted", []string{home}, Run{Start: app, Trusted: true},
			Decision{Folders: []string{home}, Above: home}, Decision{Folders: []string{home}}},
		{"a linked start's folder", []string{repo}, Run{Start: linked}, Decision{Folders: []string{repo}, Untrusted: repo},
			Decision{Folders: []string{repo}, Untrusted: repo}},
		{"a linked start's folder, trusted", []string{repo}, Run{Start: linked, Trusted: true}, Decision{Folders: []string{repo}},
			Decision{Folders: []string{repo}}},
		{"above a linked start's folder", []string{above}, Run{Start: linked}, Decision{Folders: []string{above}, Untrusted: above},
			Decision{Folders: []string{above}}},
		{"a linked start, trusted", nil, Run{Start: linked, Trusted: true}, Decision{Folders: []string{repo}, Added: repo, Own: []string{repo}},
			Decision{Folders: []string{repo}, Added: repo, Own: []string{repo}}},
	} {
		tc.run.Workspace, tc.run.Shared = work, true
		for person, want := range map[bool]Decision{false: tc.other, true: tc.direct} {
			tc.run.Person = person
			if got := Decide(tc.listed, tc.run); !reflect.DeepEqual(got, want) {
				t.Errorf("%s (person %t): a start decides %+v, want %+v", tc.name, person, got, want)
			}
		}
	}
}

// AN EDIT TOUCHES THE ENTRIES IT NAMES AND NO OTHER BYTE, not the order, spelling or
// layout of the entries beside them, and what one edit added the next takes out
// again to the byte.
//
// Mutations, each red: write the list anew; add to the first of two spellings; set
// the added entry apart by nothing; report a change where there is none.
func TestAnEditOfTheTrustedFoldersTouchesItsOwnEntriesAlone(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		drop      []string
		add, want string
		back      string // after the added entry is dropped again; raw where unset
	}{
		{name: "on a line", raw: `{"a":1,"trustedFolders":["/b","/a"]}`, add: "/w", want: `{"a":1,"trustedFolders":["/b","/a","/w"]}`},
		{name: "a line each", raw: "// c\n{\n \"trustedFolders\": [\n  \"/b\",\n  \"\\u002fa\"\n ]\n}\n", add: "/w",
			want: "// c\n{\n \"trustedFolders\": [\n  \"/b\",\n  \"\\u002fa\",\n  \"/w\"\n ]\n}\n"},
		{name: "an empty list", raw: `{"trustedFolders":[ ]}`, add: "/w", want: `{"trustedFolders":["/w" ]}`},
		{name: "two spellings", raw: `{"trusted_folders":["/a"],"trustedFolders":["/b"]}`, add: "/w",
			want: `{"trusted_folders":["/a"],"trustedFolders":["/b","/w"]}`},
		{name: "no key", raw: `{"a":1}`, add: "/w", want: `{"trustedFolders":["/w"],"a":1}`, back: `{"trustedFolders":[],"a":1}`},
		{name: "no file", add: "/w", want: `{"trustedFolders":["/w"]}` + "\n", back: `{"trustedFolders":[]}` + "\n"},
		{name: "a null", raw: `{"trustedFolders":null}`, add: "/w", want: `{"trustedFolders":["/w"]}`, back: `{"trustedFolders":[]}`},
		{name: "the first, the middle and the last", raw: `{"trustedFolders":[ "/x", "/b" , "/x","/c", "/x" ],"trusted_folders":["/x"]}`,
			drop: []string{"/x"}, want: `{"trustedFolders":[ "/b" , "/c" ],"trusted_folders":[]}`},
		{name: "one out, one in", raw: `{"trustedFolders":["/x", "/b"]}`, drop: []string{"/x"}, add: "/w",
			want: `{"trustedFolders":["/b","/w"]}`, back: `{"trustedFolders":["/b"]}`},
		{name: "nothing to do", raw: `{"trustedFolders":["/b", "/b"]}`, drop: []string{"/x"}},
		{name: "no list, nothing to add", raw: `{"a":1}`, drop: []string{"/x"}},
	} {
		got, changed, err := Edit([]byte(tc.raw), tc.drop, tc.add)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		want := tc.want
		if want == "" {
			want = tc.raw
		}
		if string(got) != want || changed != (tc.want != "") {
			t.Errorf("%s: the edit answers %q, changed %t; want %q", tc.name, got, changed, want)
		}
		if tc.add == "" {
			continue
		}
		back := tc.back
		if back == "" {
			back = tc.raw
		}
		if got, _, err = Edit(got, []string{tc.add}, ""); err != nil || string(got) != back {
			t.Errorf("%s: taking the entry out again leaves %q (%v), want %q", tc.name, got, err, back)
		}
	}
	if _, _, err := Edit([]byte(`{"trustedFolders":"/a"}`), nil, "/w"); err == nil {
		t.Error("a file Copilot could not read was edited")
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
