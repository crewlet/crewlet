package nodeshape_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/nodebudget/nodeshape"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// stated is a stretch of a page under docs/ that names memory lines by the
// reference's terms: from the text that opens it to the text after it, and the
// terms it relies on.
type stated struct {
	page, from, to string
	terms          []string
}

var statedIn = []stated{
	{"concepts/gitlet.md", "**The budget.** A Gitlet node reads its memory", "**Damage and repair.**", []string{
		"executor's pools", "answers in flight", "page cache", "stores' rebuilds", "read lane", "serving share",
		"background budget", "boxes' line", "transcript reads", "readings' floor", "set of stage buffers",
		"transfer's memory", "core's memory", "background's floor", "default transfers"}},
	{"concepts/configuration.md", "- **`max_processes`**: the git processes the node runs", "- **`max_checks`**", []string{
		"read lane", "transfer's memory", "serving share", "background's floor", "executor's pools",
		"object store's buffers", "answers in flight", "page cache"}},
	{"concepts/object-store.md", "- **A read takes memory only as fast", "- **Credentials** are", []string{
		"object store's buffers"}},
	{"concepts/object-store.md", "Every pass first checks that the node keeps its memory floors", "3. **Restart every node",
		[]string{"object store's buffers"}},
	{"concepts/code-sandbox.md", "**Every store rebuild of a process shares another room**", "### A running job's session, saved as it works", []string{
		"stores' rebuilds"}},
	{"guides/deployment.md", "so a node hosting boxes keeps a line of its memory for its", "Set `GOMEMLIMIT` yourself",
		[]string{"stores' rebuilds", "transfer's memory", "executor's pools", "set of stage buffers", "readings' floor",
			"further reading", "seal and first restore", "further restore", "answers in flight",
			"object store's buffers", "serving share", "core's memory", "background's floor", "boxes' line",
			"parent process"}},
	{"guides/deployment.md", "A node gives its store **a share of its memory**", "A keyed read is about a tenth",
		[]string{}},
	{"guides/deployment.md", "- **Memory for its transfers, cores for its reads.**", "reads and background indexing",
		[]string{"transfer's memory"}},
	{"guides/deployment.md", "the LARGE Gitlet node", "The node that publishes also holds:", []string{
		"executor's pools", "answers in flight", "page cache", "read lane", "stores' rebuilds", "background's floor"}},
}

// sizedIn is each stretch that says a node needs memory and leaves how much to
// the reference, naming no line of it.
var sizedIn = []stated{
	{"guides/gitlet.md", "and memory for one compaction of a repository", "says how to size them.", nil},
	{"getting-started/installation.md", "**Memory, for Gitlet beside seats.**", "Also worth having", nil},
	{"getting-started/quickstart.md", "A node hosting it beside its seats", "- Fill in the [founder seat]", nil},
	{"concepts/scaling.md", "**A Gitlet node is sized by its memory before its disk.**", "**One Gitlet node writes", nil},
	{"concepts/email.md", "### How much memory it needs", "### The DNS entries", nil},
}

// text is the stretch, its white space made single spaces.
func (s stated) text(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), "docs", filepath.FromSlash(s.page)))
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Join(strings.Fields(string(raw)), " ")
	_, rest, opens := strings.Cut(page, s.from)
	text, _, closes := strings.Cut(rest, s.to)
	if !opens || !closes {
		t.Fatalf("docs/%s holds no stretch from %q to %q: say here where its memory lines are named", s.page,
			s.from, s.to)
	}
	return s.from + text
}

// terms is every term the reference defines, in lower case: what it sets in
// bold at the head of a table's row.
func terms(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`(?m)^\| \*\*([^*]+)\*\* \|`).FindAllStringSubmatch(
		nodeshape.MemoryReference(), -1) {
		out = append(out, strings.ToLower(m[1]))
	}
	if len(out) == 0 {
		t.Fatal("the reference defines no term, so this gate is asserting nothing")
	}
	return out
}

// EVERY MEMORY LINE A PAGE NAMES IS ONE THE REFERENCE DEFINES: a page gives no
// figure, so a term the reference has under another name leaves its reader with
// neither. The terms each stretch relies on are in it and defined, and a link to
// the reference is worded as a term or as the page's title.
//
// Mutations, each red: rename a term in the generator; reword one on a page;
// link the reference by words it does not define.
func TestEveryMemoryLineAPageNamesIsOneTheReferenceDefines(t *testing.T) {
	t.Parallel()
	defined := terms(t)
	for _, s := range statedIn {
		text := strings.ToLower(s.text(t))
		for _, term := range s.terms {
			if !strings.Contains(text, term) {
				t.Errorf("docs/%s no longer names %q", s.page, term)
			}
			if !slices.Contains(defined, term) {
				t.Errorf("docs/%s names %q, which the reference does not define; it defines %q", s.page, term, defined)
			}
		}
	}
	link, links := regexp.MustCompile(`\[([^\]]+)\]\([^)]*\bmemory\.md(?:#[^)]*)?\)`), 0
	docs := filepath.Join(sourcetree.Root(t), "docs")
	err := filepath.WalkDir(docs, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, m := range link.FindAllStringSubmatch(string(raw), -1) {
			links++
			words := strings.ToLower(strings.Join(strings.Fields(m[1]), " "))
			if title := strings.TrimSuffix(words, "s") == "memory line"; !title && !slices.Contains(defined, words) {
				rel, _ := filepath.Rel(docs, path)
				t.Errorf("docs/%s links the reference as %q, neither its title nor a term it defines", rel, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if links == 0 {
		t.Error("no page links the reference, so this gate is asserting nothing")
	}
}

// A FIGURE THE REFERENCE PRINTS DOES NOT COME BACK TO A PAGE THAT GAVE IT UP: a
// figure stated twice is rewritten in two files by every change that moves it. A
// power of two is let by: it is a part's, a buffer's or a file's bound on these
// pages as often as a line of the reference's.
//
// Mutation: state any MiB figure of the reference's in one of the stretches.
func TestAFigureTheReferencePrintsStaysOffThePages(t *testing.T) {
	t.Parallel()
	printed := figures(nodeshape.MemoryReference())
	if len(printed) < 50 {
		t.Fatalf("the reference prints %d figures, so this gate is asserting next to nothing", len(printed))
	}
	for _, s := range statedIn {
		for _, m := range binaryBytes.FindAllString(s.text(t), -1) {
			if printed[m] && !powerOfTwo.MatchString(m) {
				t.Errorf("docs/%s states %s, a figure crewlet reference memory prints: name the line by its term "+
					"and link docs/reference/memory.md", s.page, m)
			}
		}
	}
}

// A PAGE THAT SAYS A NODE NEEDS MEMORY LINKS HOW MUCH, AND STATES NONE: a power
// of two and a figure the reference does not print count here too, since a wrong
// one is a node an operator buys that is refused at boot.
//
// Mutations, each red: say a node running seats beside Gitlet needs 4 GiB, or 8;
// drop the link from one of the stretches.
func TestAPageThatSizesANodeLinksTheReference(t *testing.T) {
	t.Parallel()
	for _, s := range sizedIn {
		text := s.text(t)
		if found := binaryBytes.FindAllString(text, -1); len(found) > 0 {
			t.Errorf("docs/%s sizes a node at %q: link docs/reference/memory.md, which prints what one boots from",
				s.page, found)
		}
		if !strings.Contains(text, "(../reference/memory.md") {
			t.Errorf("docs/%s says a node needs memory and does not link docs/reference/memory.md: %s", s.page, text)
		}
	}
}

// THE EMAIL GUIDE NAMES A SERVER LARGE ENOUGH, AND NOT MUCH LARGER. Its reader
// rents the server before there is a node to ask, so it is the one page that
// states a size, and the size is held to what a mail server boots from: at the
// checks two models have where nothing is set, alone and with agents beside it.
//
// Mutations, each red: say 4 GiB of the one, or 10 or 16 of the other.
func TestTheEmailGuideNamesAServerThatIsLargeEnough(t *testing.T) {
	t.Parallel()
	guide := stated{"guides/email.md", "| Memory |", "| Port 25 |", nil}.text(t)
	_, table, _ := strings.Cut(nodeshape.MemoryReference(), "### The least memory of a mail server")
	var least []string
	for _, row := range strings.Split(table, "\n") {
		if cells := strings.Split(row, "|"); strings.HasPrefix(row, "| `data`") {
			least = append(least, strings.TrimSpace(cells[len(cells)-2]))
		}
		if len(least) == 2 {
			break
		}
	}
	says := binaryBytes.FindAllString(guide, -1)
	if len(says) != 2 || len(least) != 2 {
		t.Fatalf("the guide names the servers %q and the reference the least %q, want two of each", says, least)
	}
	for i := range least {
		if has, needs := mebibytes(t, says[i]), mebibytes(t, least[i]); has < needs || has > needs*5/4 {
			t.Errorf("docs/guides/email.md says %s where a mail server boots from %s: name the next size up",
				says[i], least[i])
		}
	}
}

// mebibytes is a figure as the pages write one, in MiB; one without a unit is
// of a table whose cells are.
func mebibytes(t *testing.T, figure string) float64 {
	t.Helper()
	words := strings.Fields(figure)
	unit := 1.0
	switch words[len(words)-1] {
	case "GiB":
		unit, words = 1024, words[:len(words)-1]
	case "MiB":
		words = words[:len(words)-1]
	}
	n, err := strconv.ParseFloat(strings.Join(words, ""), 64)
	if err != nil {
		t.Fatalf("%q is no figure: %v", figure, err)
	}
	return n * unit
}

// binaryBytes is a figure in MiB or GiB as the pages write one, its thousands
// apart.
var binaryBytes = regexp.MustCompile(`\b\d{1,3}(?: \d{3})*(?:\.\d+)? [MG]iB\b`)

// shapeCell is an example node's memory and cores: what a page may name to say
// which row it means, and no figure of the reference's.
var shapeCell = regexp.MustCompile(`\| \d+ GiB, \d+ cores? \|`)

var powerOfTwo = regexp.MustCompile(`^(?:1|2|4|8|16|32|64|128|256|512|1 024|2 048|4 096|8 192|16 384) [MG]iB$`)

// figures is every figure reference gives in MiB or GiB, with its unit: those
// written with it, the example nodes' own sizes aside, and the whole-number
// cells of the table whose unit is above it.
func figures(reference string) map[string]bool {
	out := map[string]bool{}
	for _, m := range binaryBytes.FindAllString(shapeCell.ReplaceAllString(reference, "|"), -1) {
		out[m] = true
	}
	_, table, _ := strings.Cut(reference, "In MiB, rounded")
	rows := strings.Split(strings.Split(table, "\n\n")[1], "\n")
	header := strings.Split(rows[0], "|")
	for _, row := range rows[2:] {
		for i, cell := range strings.Split(row, "|") {
			count := strings.Contains(header[i], "ransfers") // a count, not a memory
			if cell = strings.TrimSpace(cell); !count && wholeCell.MatchString(cell) {
				out[cell+" MiB"] = true
			}
		}
	}
	return out
}

var wholeCell = regexp.MustCompile(`^\d{1,3}(?: \d{3})*$`)

// THE REFERENCE IS THE SAME WHEREVER IT IS BUILT: the docs site prints it on a
// machine of its own, and a figure read from the cores it runs on would state a
// node of the builder's. Not parallel: it sets the process's GOMAXPROCS.
//
// Mutation: size a shape's sets, restores or connections by GOMAXPROCS.
func TestTheReferenceReadsNoMachine(t *testing.T) {
	want := nodeshape.MemoryReference()
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(37))
	if got := nodeshape.MemoryReference(); got != want {
		t.Error("the reference differs on 37 cores: a shape is sized by the machine that prints it")
	}
}
