package appgate

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// apps are the integrations that were ever built in, each by its name's letters alone.
// One that moved out stays here, or its name could come back.
var apps = []string{
	"admob", "adsense", "appleads", "appstoreconnect", "atlassian", "aws", "cloudflare", "confluence", "datadog",
	"digitalocean", "expo", "github", "gitlab", "googleads", "googleanalytics", "googlecloud", "googleplay", "jira",
	"metaads", "scaleway", "searchconsole", "slack",
}

// own are the packages of the integrations that are built in still, with all beneath them.
var own = []string{
	"admob", "adsense", "appleads", "appstoreconnect", "atlassian", "atlassianhost", "aws", "cloudflare", "confluence",
	"datadog", "digitalocean", "expo", "github", "gitlab", "googleads", "googleanalytics", "googleauth", "googlecloud",
	"googlegrowth", "googleplay", "jira", "metaads", "scaleway", "searchconsole", "slack",
}

// elsewhere are the words that hold an app's name and mean something else.
var elsewhere = regexp.MustCompile(`(?i)\b(?:raw\.githubusercontent|github|gitlab)\.com/[\w.-]+/[\w.-]+` +
	`|\.github\b|\bGITHUB_ACTIONS\b|\bgithub[ -]copilot\b`)

// NO FILE NAMES AN APP THAT IT DID NOT NAME BEFORE, outside the app's own packages: each
// file names exactly what named and stays record for it.
//
// Mutations, each red: a constant of a file without an entry called after an app; an entry
// with one app more; an entry of a file that is gone; a file of the dashboard that names one.
func TestNoFileNamesAnAppAnew(t *testing.T) {
	t.Parallel()
	found, files, err := namesIn(sourcetree.Root(t))
	if err != nil {
		t.Fatal(err)
	}
	if files.engine < 2000 || files.dashboard < 500 {
		t.Fatalf("read %d Go files and %d of the dashboard's, which is not all of them", files.engine, files.dashboard)
	}
	recorded := map[string][]string{}
	for file, names := range named {
		recorded[file] = strings.Fields(names)
	}
	for why, of := range stays {
		for file, names := range of {
			for _, app := range strings.Fields(names) {
				if slices.Contains(recorded[file], app) {
					t.Errorf("%s has %s recorded twice, once as %q: a name is to leave, or has one reason not to", file, app, why)
				}
				recorded[file] = append(recorded[file], app)
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(found)) {
		for _, app := range found[file] {
			if !slices.Contains(recorded[file], app) {
				t.Errorf("%s names %s. The engine holds what every integration can use, so what is this app's alone belongs in "+
					"its module, or in its own package until it has moved. Where the file was split or renamed, move its entry "+
					"in internal/appgate's inventory", file, app)
			}
		}
	}
	for _, file := range slices.Sorted(maps.Keys(recorded)) {
		for _, app := range recorded[file] {
			if !slices.Contains(found[file], app) {
				t.Errorf("%s no longer names %s: take that out of its entry in internal/appgate's inventory", file, app)
			}
		}
	}
}

// AN APP'S OWN PACKAGE IS ONE THAT IS THERE: one that left takes its line in own along, or
// a new package of that name would name what it likes.
func TestEachOwnPackageIsThere(t *testing.T) {
	t.Parallel()
	for _, pkg := range own {
		if _, err := os.Stat(filepath.Join(sourcetree.Root(t), "internal", pkg)); err != nil {
			t.Errorf("own has %s, which is no package any more: %v", pkg, err)
		}
	}
}

// A NAME IS FOUND HOWEVER CODE SPELLS IT, and a word that only holds its letters is not.
func TestANameIsFoundHoweverCodeSpellsIt(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]string{
		"var KindGitHub = 1":                                 "github",
		"var githubAppPage, newGITLABToken = 1, 2":           "github gitlab",
		"var x = \"setup/github_app_state\"":                 "github",
		"var x = `Google  Ads and google-play`":              "googleads googleplay",
		"var x = \"app_store_connect\" + \"AWS account\"":    "appstoreconnect aws",
		"var x = datadog.Status":                             "datadog",
		"var DigitalOcean, metaAds int":                      "digitalocean metaads",
		"var x = \"https://slack.com/api\"":                  "slack",
		"var export, exponent, laws, slacken, expose = 1, 2": "",
		"var x = \"github.com/acme/shop and .github/x\"":     "",
		"var x = \"GitHub Copilot, on GITHUB_ACTIONS\"":      "",
		"var x = \"GitHub Copilot and GitHub\"":              "github",
		"var x = \"a click at Google. Ads follow\"":          "",
		"// GitHub\nvar x = 1 /* Jira */":                    "",
		"import \"github.com/acme/slack\"":                   "",
		"import (\n\tjira \"x\"\n\t\"slack\"\n)\nvar x int":  "",
	} {
		if got := strings.Join(namesInGo([]byte("package p\n\n"+src+"\n")), " "); got != want {
			t.Errorf("%s names %q, want %q", src, got, want)
		}
	}
	for src, want := range map[string]string{
		`const mark = { slack: 1 }; // GitHub`:             "slack",
		"// GitHub\nconst x = \"Expo\"; // Jira\n":         "expo",
		"/* GitHub\n * Jira */\nconst x = \"GitLab\";":     "gitlab",
		`<a href="https://github.com/crewlet/crewlet">`:    "",
		`<a href="https://api.slack.com/apps">Jira's</a>`:  "jira slack",
		`import { x } from "./githubRules";`:               "github",
		`const s = "https://x.example"; const t = "Expo";`: "expo",
	} {
		if got := strings.Join(namesInScript([]byte(src)), " "); got != want {
			t.Errorf("%s names %q, want %q", src, got, want)
		}
	}
}

// read is how many files the walk read.
type read struct{ engine, dashboard int }

// namesIn are the apps that each file of the engine and of the dashboard names, by its
// path from root, without the files that name none.
func namesIn(root string) (map[string][]string, read, error) {
	found, files := map[string][]string{}, read{}
	err := sourcetree.Walk(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipped(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		names, count := namesInGo, &files.engine
		switch base := path.Base(rel); {
		case strings.HasSuffix(base, "_test.go"), strings.Contains(base, ".test."), strings.HasPrefix(base, "testing."):
			return nil
		case strings.HasPrefix(rel, "dashboard/src/") && (strings.HasSuffix(base, ".ts") || strings.HasSuffix(base, ".tsx")):
			names, count = namesInScript, &files.dashboard
		case !strings.HasSuffix(base, ".go"):
			return nil
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		*count++
		if said := names(raw); len(said) > 0 {
			found[rel] = said
		}
		return nil
	})
	return found, files, err
}

// skipped is a directory that is not read: an app's own package, one that serves tests,
// and what no build of the engine reads.
func skipped(rel string) bool {
	base := path.Base(rel)
	if pkg, in := strings.CutPrefix(rel, "internal/"); in && slices.Contains(own, pkg) {
		return true
	}
	return base == "testdata" || base == "test" && strings.HasPrefix(rel, "dashboard/") || rel != "." && strings.HasSuffix(base, "test") && strings.HasPrefix(rel, "internal/")
}

// namesInGo are the apps that a Go file names, in the order of [apps].
func namesInGo(src []byte) []string {
	var s scanner.Scanner
	files := token.NewFileSet()
	s.Init(files.AddFile("", files.Base(), len(src)), src, nil, 0)
	all, importing, group := map[string]bool{}, false, false
	for {
		_, tok, text := s.Scan()
		switch {
		case tok == token.EOF:
			return inOrder(all)
		case tok == token.IMPORT:
			importing = true
		case importing && tok == token.LPAREN:
			group = true
		case importing && (tok == token.RPAREN || tok == token.SEMICOLON && !group):
			importing, group = false, false
		case !importing && (tok == token.IDENT || tok == token.STRING):
			note(all, text)
		}
	}
}

// comments of a script. What follows `//` in an address is none, as it follows a colon.
var comments = regexp.MustCompile(`(?s)/\*.*?\*/|(?m-s:(^|[^:"'` + "`" + `\w])//.*$)`)

// namesInScript are the apps that a file of the dashboard's names, in the order of [apps].
// Its words are read without a parser: what is not a comment is code or text.
func namesInScript(src []byte) []string {
	all := map[string]bool{}
	note(all, string(comments.ReplaceAll(src, []byte("$1\n"))))
	return inOrder(all)
}

func inOrder(all map[string]bool) []string { return slices.Sorted(maps.Keys(all)) }

// begins are the letters that an app's name can begin with, and whether they are all of it.
var begins = func() map[string]bool {
	out := map[string]bool{}
	for _, app := range apps {
		for i := 1; i < len(app); i++ {
			if !out[app[:i]] {
				out[app[:i]] = false
			}
		}
		out[app] = true
	}
	return out
}()

// note adds the apps that text names: a run of whole words whose letters are the app's.
// What stands [elsewhere] is looked for only in a text that names one, which few do.
func note(all map[string]bool, text string) {
	if len(appsOf(text)) == 0 {
		return
	}
	for _, app := range appsOf(elsewhere.ReplaceAllString(text, "\n")) {
		all[app] = true
	}
}

func appsOf(text string) []string {
	var out []string
	words := wordsOf(text)
	for i := range words {
		name := ""
		for j := i; j < len(words) && (j == i || words[j].joined); j++ {
			name += words[j].text
			whole, begun := begins[name]
			if !begun {
				break
			}
			if whole {
				out = append(out, name)
			}
		}
	}
	return out
}

// word is one word in lower case, and whether only a space, a hyphen or an underscore, or
// nothing, stands before it.
type word struct {
	text   string
	joined bool
}

// wordsOf splits text where its letters end and where a capital begins a word, so that
// GitHubApp is git, hub and app, and AWSRole is aws and role.
func wordsOf(text string) []word {
	var out []word
	rs := []rune(text)
	joined := false
	for i := 0; i < len(rs); {
		if !unicode.IsLetter(rs[i]) {
			joined = joined && strings.ContainsRune(" _-\t", rs[i])
			i++
			continue
		}
		end := i + 1
		if unicode.IsUpper(rs[i]) {
			for end < len(rs) && unicode.IsUpper(rs[end]) {
				end++
			}
			if end-i > 1 && end < len(rs) && unicode.IsLower(rs[end]) {
				end-- // the last capital begins the next word
			} else if end-i == 1 {
				for end < len(rs) && unicode.IsLower(rs[end]) {
					end++
				}
			}
		} else {
			for end < len(rs) && unicode.IsLower(rs[end]) {
				end++
			}
		}
		out = append(out, word{strings.ToLower(string(rs[i:end])), joined})
		joined, i = true, end
	}
	return out
}
