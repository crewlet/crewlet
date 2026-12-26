package harnesscheck

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// keysAsked is what the installed Hermes takes for a key, asked under its own interpreter:
// its list of the values that are none, its answer for each of argv[1], and how each comes
// out of a login's file, in a home of its own.
const keysAsked = `import json, os, sys, tempfile
home = tempfile.mkdtemp()
os.environ["HERMES_HOME"] = home
texts = json.loads(sys.argv[1])
with open(os.path.join(home, ".env"), "w", encoding="utf-8") as file:
    file.writelines("CHECK_%d_API_KEY=%s\n" % (i, json.dumps(text, ensure_ascii=False)) for i, text in enumerate(texts))
from hermes_cli.auth import _PLACEHOLDER_SECRET_VALUES, has_usable_secret
from hermes_cli.env_loader import load_hermes_dotenv
load_hermes_dotenv()
takes = [has_usable_secret(os.environ.get("CHECK_%d_API_KEY" % i)) for i in range(len(texts))]
print("crewlet-keys " + json.dumps({"none": sorted(_PLACEHOLDER_SECRET_VALUES), "takes": takes}))
`

// takesKeys holds this build's answer for which values the harness takes for a key
// ([harnessprofile.HoldingOf]) to the harness's own.
func (f *fact) takesKeys(t *testing.T, box sandbox.Sandbox) {
	texts := append([]string{"", " ", "abc", "abcd", "own key", "sk-xxxx", "sk-xxxy", "ghp_", "hf_X", "xx-x_ x", "----",
		"your_own_here", "your_here", "your_own_key", "\u201c\u201d", "\u201cown-key\u201d", "\u043a\u043b\u044e\u0447", "op://a/b"}, harnessprofile.NoKeys...)
	for _, word := range harnessprofile.NoKeys {
		texts = append(texts, "A"+word)
	}
	asked, err := json.Marshal(texts)
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(box.Home(), "keys.py")
	writeFile(t, script, keysAsked)
	res, err := box.Exec(t.Context(), shellword.Login("hermes --run-module cProfile -o /dev/null "+shellword.Quote(script)+" "+
		shellword.Quote(string(asked))+" < /dev/null"), sandbox.ExecOptions{TimeoutSec: 120})
	if err != nil {
		t.Fatalf("asking which values are a key: %v", err)
	}
	var says struct {
		None  []string
		Takes []bool
	}
	_, said, _ := strings.Cut(res.Stdout, "crewlet-keys ")
	said, _, _ = strings.Cut(said, "\n")
	if json.Unmarshal([]byte(said), &says) != nil || len(says.Takes) != len(texts) {
		f.broke("it did not say which values it takes for a key, as the releases this build read do: %.600s", res.Stderr)
		return
	}
	if want := slices.Sorted(slices.Values(harnessprofile.NoKeys)); !slices.Equal(says.None, want) {
		f.broke("the values it takes for no key are %q, and this build has %q (harnessprofile.NoKeys)", says.None, want)
	}
	differs := map[string]bool{}
	for i, text := range texts {
		if says.Takes[i] != (harnessprofile.HoldingOf(text) == harnessprofile.HoldsKey) {
			differs[strconv.QuoteToASCII(text)] = says.Takes[i]
		}
	}
	if len(differs) > 0 {
		f.broke("it takes each of these for a key or not, and this build the other way: %v", differs)
	}
}
