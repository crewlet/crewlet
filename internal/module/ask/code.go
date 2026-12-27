package ask

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/codehost"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// codeWithin bounds each question about the company's code, which an agent waits for, or
// somebody with a page open.
const codeWithin = time.Minute

// The most an answer about code may hold. MORE IS REFUSED AND NEVER CUT, since what is cut
// off could be the check that failed, or the label that keeps a change from being merged.
const (
	maxPeople       = 1000
	maxReports      = 5000
	maxRepositories = 10_000
	maxPaths        = 10_000
	maxFiles        = 10_000 // of the names asked for, which an answer of 4 MiB has room for
	maxName         = 1000   // of a label, a check and a branch, which no host lets grow to that
)

// CodeQuestion is what every question about code has: the agent it is asked as, whose
// account says what may be seen.
type CodeQuestion struct {
	Question
	Agent Agent `json:"agent"`
}

// CodeChangeQuestion asks how a change stands ([codehost.Facts]). Reviews and Files ask for
// what costs more requests ([codehost.Want]).
type CodeChangeQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Reviews    bool   `json:"reviews"`
	Files      bool   `json:"files"`
}

// CodeChecksQuestion asks what a branch requires, and what was reported on a commit.
type CodeChecksQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	Branch     string `json:"branch"`

	// Commit is left out for the branch's newest.
	Commit string `json:"commit,omitempty"`

	// Declared is that the reports are wanted even where the branch requires nothing.
	Declared bool `json:"declared"`
}

// CodeContainsQuestion asks whether a commit, or the newest of a branch, holds another.
type CodeContainsQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	Ancestor   string `json:"ancestor"`
	Commit     string `json:"commit,omitempty"`
	Branch     string `json:"branch,omitempty"`
}

// CodeMergeQuestion has a change merged, at exactly this head.
type CodeMergeQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Method     string `json:"method"`
}

// CodeRepositoriesQuestion asks for every repository the agent's account covers.
type CodeRepositoriesQuestion struct{ CodeQuestion }

// CodeBranchesQuestion asks for a repository's branches.
type CodeBranchesQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
}

// CodeAnswer is the part that every answer about code has.
type CodeAnswer struct {
	// Refused is that the account may not see or do this, or that what is asked for is not
	// there for it: another agent's account may have more.
	Refused *Refused `json:"refused,omitempty"`
}

func (a *CodeAnswer) no() *Refused { return a.Refused }

// answersCode is an answer about code.
type answersCode interface {
	answers
	no() *Refused
}

// CodeChangeAnswer is a change as the host has it now.
type CodeChangeAnswer struct {
	codehost.Facts
	CodeAnswer
}

// CodeChecksAnswer is what [codehost.Checks] is made of.
type CodeChecksAnswer struct {
	Required []codehost.Required `json:"required"`
	Unsaid   bool                `json:"unsaid,omitempty"`

	// Reports are the newest first: of one reporter's on one check the first counts.
	Reports []CodeReport      `json:"reports"`
	Unread  []codehost.Unread `json:"unread,omitempty"`
	CodeAnswer
}

// CodeReport is one report of a check.
type CodeReport struct {
	codehost.Report

	// Account is the account whose word it is, as an agent's is named, and empty where it
	// is the host's own. AN AGENT'S COUNTS FOR NOTHING, so one that may be an agent's says
	// whose it is.
	Account string `json:"account,omitempty"`
}

// CodeContainsAnswer is whether it does.
type CodeContainsAnswer struct {
	Contains *bool `json:"contains"`
	CodeAnswer
}

// CodeMergeAnswer is the commit that the base moved to, or why it did not move.
type CodeMergeAnswer struct {
	Commit  string  `json:"commit,omitempty"`
	NotMade NotMade `json:"not_made,omitempty"`
	CodeAnswer
}

// NotMade is why a host did not merge a change that the account may merge.
type NotMade string

const (
	// NotMadeMoved is a change whose head is another commit by now.
	NotMadeMoved NotMade = "moved"

	// NotMadeHeld is one that the host does not merge as it stands: a conflict, or a rule
	// of its branch.
	NotMadeHeld NotMade = "held"
)

// notMade is what the engine calls each.
var notMade = map[NotMade]error{NotMadeMoved: codehost.ErrMoved, NotMadeHeld: codehost.ErrHeld}

// CodeRepositoriesAnswer is every repository an account covers.
type CodeRepositoriesAnswer struct {
	Repositories []CodeRepository `json:"repositories"`
	CodeAnswer
}

// CodeRepository is one, by its path and its default branch.
type CodeRepository struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty" untrusted:"name"`
	Archived bool   `json:"archived,omitempty"`

	// Stamp is any text that is another one once the default branch may have moved, and
	// left out where the host says nothing of the kind: the time of the last push. A
	// repository with the stamp it was read at is not asked about.
	Stamp string `json:"stamp,omitempty"`
}

// CodeBranchesAnswer is a repository's branches, and whether it has more than these.
type CodeBranchesAnswer struct {
	Branches []string `json:"branches" untrusted:"name"`
	More     bool     `json:"more,omitempty"`
	CodeAnswer
}

// CodeCommitQuestion asks for the newest commit of a branch.
type CodeCommitQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
}

// CodeCommitAnswer is its id, empty where the branch has none.
type CodeCommitAnswer struct {
	Commit *string `json:"commit"`
	CodeAnswer
}

// CodeFilesQuestion asks for the files a commit's tree has.
type CodeFilesQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	Commit     string `json:"commit"`

	// Names are what the last part of a path may be, whatever its case, each a pattern of
	// [path.Match]. A file of another name is of no use, so the program leaves it out.
	Names []string `json:"names"`
}

// CodeFilesAnswer is each regular file: no directory, no submodule and no symbolic link.
type CodeFilesAnswer struct {
	Files []CodeFile `json:"files"`

	// Over is that these are not all: the host lists no more, or there are more than an
	// answer takes.
	Over bool `json:"over,omitempty"`
	CodeAnswer
}

// CodeFile is one, by the id git gives its bytes. Size is left out where the host's list
// does not say it.
type CodeFile struct {
	Path string `json:"path"`
	ID   string `json:"id"`
	Size *int64 `json:"size,omitempty"`
}

// CodeFileQuestion asks for the bytes of one, by its id.
type CodeFileQuestion struct {
	CodeQuestion
	Repository string `json:"repository"`
	ID         string `json:"id"`

	// Most is how many bytes are read. Of a longer one nothing is.
	Most int64 `json:"most"`
}

// CodeFileAnswer is them, which may be none, or that there are more than were asked for.
type CodeFileAnswer struct {
	Bytes *[]byte `json:"bytes,omitempty"`
	Over  bool    `json:"over,omitempty"`
	CodeAnswer
}

type counted struct{}

// Counting is ctx under which each request that a question about code sends to the vendor is
// counted into sent, as [net/http/httptrace.WithClientTrace] watches what a client does.
func Counting(ctx context.Context, sent *atomic.Int64) context.Context {
	return context.WithValue(ctx, counted{}, sent)
}

// code has the program answer one question about the company's code as agent.
//
// THREE ANSWERS ARE NONE, and each is told apart: the account may not have it (a
// [*Refused]), the host asks for fewer requests ([codehost.ErrWait]), and anything else.
// Whether the host asks for that is the engine's to see and not the program's to say.
func (a *Asker) code(ctx context.Context, do Do, agent string, question func(CodeQuestion) asks, answer answersCode) error {
	asked, err := a.question(ctx, do, codeWithin)
	if err != nil {
		return err
	}
	who, err := a.agent(ctx, agent)
	if err != nil {
		return err
	}
	var busy atomic.Bool
	sent, _ := ctx.Value(counted{}).(*atomic.Int64)
	may := allowed{agents: []string{agent}, writes: do == DoCodeMerge, own: true, within: codeWithin, sent: sent, busy: &busy}
	err = a.ask(ctx, do, may, question(CodeQuestion{Question: asked, Agent: who}), answer)
	if no := answer.no(); err == nil && no != nil {
		err = no
	}
	if err != nil && busy.Load() {
		return errors.Join(codehost.ErrWait, err)
	}
	return err
}

// CodeChange has the program read change number of the repository at path.
func (a *Asker) CodeChange(ctx context.Context, agent, path string, number int, want codehost.Want) (codehost.Facts, error) {
	var answer CodeChangeAnswer
	err := a.code(ctx, DoCodeChange, agent, func(q CodeQuestion) asks {
		return CodeChangeQuestion{q, path, number, want.Reviews, want.Files}
	}, &answer)
	if err != nil {
		return codehost.Facts{}, err
	}
	return answer.Facts, nil
}

// CodeChecks has the program read what branch requires, and what was reported on commit,
// or on the branch's newest where commit is empty.
func (a *Asker) CodeChecks(ctx context.Context, agent, path, branch, commit string, declared bool) (*CodeChecksAnswer, error) {
	answer := &CodeChecksAnswer{}
	err := a.code(ctx, DoCodeChecks, agent, func(q CodeQuestion) asks {
		return CodeChecksQuestion{q, path, branch, commit, declared}
	}, answer)
	if err != nil {
		return nil, err
	}
	return answer, nil
}

// CodeContains has the program say whether commit holds ancestor, or the newest of branch
// where commit is empty.
func (a *Asker) CodeContains(ctx context.Context, agent, path, ancestor, commit, branch string) (bool, error) {
	var answer CodeContainsAnswer
	err := a.code(ctx, DoCodeContains, agent, func(q CodeQuestion) asks {
		return CodeContainsQuestion{q, path, ancestor, commit, branch}
	}, &answer)
	return err == nil && *answer.Contains, err
}

// CodeMerge has the program merge change number of the repository at path, where its head
// is still head, and answers the commit its base moved to. An [Unfinished] may have merged
// it.
func (a *Asker) CodeMerge(ctx context.Context, agent, path string, number int, head, method string) (string, error) {
	var answer CodeMergeAnswer
	err := a.code(ctx, DoCodeMerge, agent, func(q CodeQuestion) asks {
		return CodeMergeQuestion{q, path, number, head, method}
	}, &answer)
	if err != nil {
		return "", err
	}
	return answer.Commit, notMade[answer.NotMade]
}

// CodeRepositories has the program list what agent's account covers.
func (a *Asker) CodeRepositories(ctx context.Context, agent string) ([]CodeRepository, error) {
	var answer CodeRepositoriesAnswer
	err := a.code(ctx, DoCodeRepositories, agent, func(q CodeQuestion) asks { return CodeRepositoriesQuestion{q} }, &answer)
	if err != nil {
		return nil, err
	}
	return answer.Repositories, nil
}

// CodeBranches has the program list the branches of the repository at path, and say whether
// it has more.
func (a *Asker) CodeBranches(ctx context.Context, agent, path string) ([]string, bool, error) {
	var answer CodeBranchesAnswer
	err := a.code(ctx, DoCodeBranches, agent, func(q CodeQuestion) asks { return CodeBranchesQuestion{q, path} }, &answer)
	if err != nil {
		return nil, false, err
	}
	return answer.Branches, answer.More, nil
}

// CodeCommit has the program look which commit branch of the repository at path is at, and
// answers "" for a branch without one.
func (a *Asker) CodeCommit(ctx context.Context, agent, path, branch string) (string, error) {
	var answer CodeCommitAnswer
	err := a.code(ctx, DoCodeCommit, agent, func(q CodeQuestion) asks { return CodeCommitQuestion{q, path, branch} }, &answer)
	if err != nil {
		return "", err
	}
	return *answer.Commit, nil
}

// CodeFiles has the program list the files that commit has of these names. over says that
// they are not all.
func (a *Asker) CodeFiles(ctx context.Context, agent, path, commit string, names []string) (files []CodeFile, over bool, err error) {
	var answer CodeFilesAnswer
	err = a.code(ctx, DoCodeFiles, agent, func(q CodeQuestion) asks { return CodeFilesQuestion{q, path, commit, names} }, &answer)
	if err != nil {
		return nil, false, err
	}
	return answer.Files, answer.Over, nil
}

// CodeFile has the program read the file with this id, of at most most bytes. over says
// that it is longer.
func (a *Asker) CodeFile(ctx context.Context, agent, path, id string, most int64) (raw []byte, over bool, err error) {
	var answer CodeFileAnswer
	err = a.code(ctx, DoCodeFile, agent, func(q CodeQuestion) asks { return CodeFileQuestion{q, path, id, most} }, &answer)
	switch {
	case err != nil:
		return nil, false, err
	case answer.Over, int64(len(*answer.Bytes)) > most:
		return nil, true, nil
	}
	return *answer.Bytes, false, nil
}

func (c *CodeChangeAnswer) judge(*module.Definition) error {
	if c.Refused != nil {
		return c.Refused.judge()
	}
	f := &c.Facts
	people := slices.Concat(f.WaitsFor, f.Reviewed, f.Approved)
	if f.Author != "" {
		people = append(people, f.Author)
	}
	switch {
	case !f.State.Valid():
		return fmt.Errorf("has a change whose state is %q, and one is %s", said(string(f.State), maxTitle), words.Or(codehost.States))
	case !f.Merges.Valid():
		return fmt.Errorf("has a change that merges %q, and it is %s", said(string(f.Merges), maxTitle), words.Or(codehost.Mergings))
	case !commitID(&f.Head) || !commitID(&f.MergedAs):
		return errors.New("has a commit by less than its whole id")
	case f.State == codehost.Open && (f.Head == "" || f.Base == ""):
		return errors.New("has an open change without its newest commit, or the branch it goes into")
	case f.State != codehost.Open && f.At.IsZero():
		return errors.New("has a change that was merged or closed, and does not say when")
	case f.Added < 0 || f.Removed < 0:
		return errors.New("has a change of fewer than no lines")
	case len(people) > maxPeople || !names(people):
		return fmt.Errorf("names more than %d accounts of a change, or one that is no id", maxPeople)
	case !fit(maxOf, f.Labels) || !fit(1, []string{f.Base}) && f.Base != "":
		return fmt.Errorf("has more than %d labels, or a label or a branch that is no name", maxOf)
	}
	// NEITHER WITH THE AUTHOR, whatever the host lets one do: nobody's word on their own
	// change is a review of it.
	for _, list := range []*[]string{&f.Reviewed, &f.Approved} {
		*list = slices.DeleteFunc(*list, func(who string) bool { return strings.EqualFold(who, f.Author) })
	}
	if len(f.Paths) > maxPaths {
		f.Paths, f.Whole = f.Paths[:maxPaths], false
	}
	f.Title, f.Why = said(f.Title, maxSaid), said(f.Why, maxFact)
	return nil
}

func (c *CodeChecksAnswer) judge(*module.Definition) error {
	if c.Refused != nil {
		return c.Refused.judge()
	}
	checks := make([]string, 0, len(c.Required)+len(c.Reports))
	for _, r := range c.Required {
		checks = append(checks, r.Name)
	}
	for _, r := range c.Reports {
		if !r.Result.Valid() {
			return fmt.Errorf("has a report that says %q, and one says %s", said(string(r.Result), maxTitle), words.Or(codehost.Results))
		}
		checks = append(checks, r.Name)
	}
	if !fit(maxReports, checks) {
		return fmt.Errorf("has more than %d checks, or one without a name", maxReports)
	}
	for i := range c.Unread {
		if c.Unread[i].Needs = said(c.Unread[i].Needs, maxFact); c.Unread[i].Needs == "" {
			return errors.New("leaves reports unread without a word about what the account needs for them")
		}
	}
	return nil
}

func (c *CodeContainsAnswer) judge(*module.Definition) error {
	switch {
	case c.Refused != nil:
		return c.Refused.judge()
	case c.Contains == nil:
		return errors.New("does not say whether the one holds the other")
	}
	return nil
}

func (c *CodeMergeAnswer) judge(*module.Definition) error {
	if c.Refused != nil {
		return c.Refused.judge()
	}
	_, known := notMade[c.NotMade]
	switch {
	case c.NotMade != "" && !known:
		return fmt.Errorf("has a merge that was not made because it is %q, and that is %s",
			said(string(c.NotMade), maxTitle), words.Or([]NotMade{NotMadeMoved, NotMadeHeld}))
	case !commitID(&c.Commit) || (c.Commit == "") != known:
		return errors.New("needs the whole id of the commit that the base moved to, or why it was not merged")
	}
	return nil
}

func (c *CodeRepositoriesAnswer) judge(d *module.Definition) error {
	if c.Refused != nil {
		return c.Refused.judge()
	}
	if len(c.Repositories) > maxRepositories {
		return fmt.Errorf("lists more than %d repositories", maxRepositories)
	}
	for _, r := range c.Repositories {
		if !d.Jobs.CodeHost.IsRepository(r.Path) || !fit(1, []string{r.Branch}) && r.Branch != "" || len(r.Stamp) > maxName {
			return fmt.Errorf("lists %q, which is not how the definition's address has a repository, or whose branch has no name, "+
				"or whose stamp is longer than %d bytes", said(r.Path, maxFact), maxName)
		}
	}
	return nil
}

func (c *CodeBranchesAnswer) judge(*module.Definition) error {
	switch {
	case c.Refused != nil:
		return c.Refused.judge()
	case !fit(maxOf, c.Branches):
		return fmt.Errorf("lists more than %d branches, or one without a name: list the first, and say more", maxOf)
	}
	return nil
}

func (c *CodeCommitAnswer) judge(*module.Definition) error {
	switch {
	case c.Refused != nil:
		return c.Refused.judge()
	case c.Commit == nil || !commitID(c.Commit):
		return errors.New("needs the whole id of the branch's newest commit, or an empty one for a branch without any")
	}
	return nil
}

func (c *CodeFilesAnswer) judge(*module.Definition) error {
	switch {
	case c.Refused != nil:
		return c.Refused.judge()
	case len(c.Files) > maxFiles:
		return fmt.Errorf("lists more than %d files: list the first, and say over", maxFiles)
	}
	for i := range c.Files {
		f := &c.Files[i]
		if f.Path == "" || f.ID == "" || !commitID(&f.ID) || f.Size != nil && *f.Size < 0 {
			return errors.New("lists a file without a path or its whole id, or of fewer than no bytes")
		}
	}
	return nil
}

func (c *CodeFileAnswer) judge(*module.Definition) error {
	switch {
	case c.Refused != nil:
		return c.Refused.judge()
	case (c.Bytes == nil) != c.Over:
		return errors.New("needs a file's bytes, or that it has more than it was asked for")
	}
	return nil
}

// fit reports whether there are at most most names, and each is one as a host has it. THEY
// ARE COMPARED, one of the host's with another and with one a rule has, so none is changed.
func fit(most int, names []string) bool {
	return len(names) <= most && !slices.ContainsFunc(names, func(s string) bool { return s == "" || len(s) > maxName })
}

// commitID makes id lower case, and reports whether it is a whole commit's or empty.
func commitID(id *string) bool {
	*id = strings.ToLower(*id)
	raw, err := hex.DecodeString(*id)
	return err == nil && slices.Contains([]int{0, 20, 32}, len(raw))
}
