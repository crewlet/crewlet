package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/words"
)

// openCodePointWait bounds the read of a box's OpenCode point, in the box as well
// ([sandbox.BoundedInBox]), so no server of it stands beside the run on the same
// database: a login imported, a server started and settled, and two answers, 0.5
// to 1.3 s each on two loaded cores (measured), on [openCodeListenWait]'s ground,
// the room a contended box needs. Past it the point is unread and the
// continuation told as a summary.
const openCodePointWait = openCodeListenWait

// openCodeSettleWait bounds the wait for the read's server to listen and to have
// started its plugins, its last question held to what is left of it. THIRTY
// SECONDS: with both answers at their bound ([openCodeCallWait]) and the server's
// stop at its own ([sandbox.JobStopGrace]) that leaves five of
// [openCodePointWait] for the login's import and the release, which past them
// cost the read, never the run. Twenty left 4 of 8 reads of 2.3.2 unread beside
// six busy loops on two cores (measured); an idle box's whole read is 5 to 9 s.
const openCodeSettleWait = 30 * time.Second

// pointAnswerBytes bounds each answer a read of a box's point keeps: OpenCode
// lists the models of the providers whose credentials the box holds, 7 to 97 KiB
// measured with one provider's key, Codex every model it knows with its
// prompts, 920 and 1,007 KB (0.171.0, 0.179.0), and a box's documents are a few
// KiB. Past it the point is unread rather than read cut.
const pointAnswerBytes = 4 << 20

// pointCleanupWait bounds the removal of a read's answers from the box, a
// `rm -rf` of a directory of three files.
const pointCleanupWait = 10 * time.Second

// The share of a model's limit OpenCode holds back below its point where no
// buffer is set, and the floor it holds back at least once the limit is twice
// it (read in 2.3.2's bundle, measured at its boundaries on 2.3.2).
const (
	openCodeShare      = 0.15
	openCodeShareFloor = 16000
)

// readBoxPoint reads, in box, where its OpenCode compacts a continued
// session's first request ([Runner.ReadBoxPoint]): the package doc's section on
// the first request judged in its box says what it reads and why. Three
// answers, as [Runner.CheckCarry]'s: a point, a mark, and an error where the
// box could not be asked. A PLUGIN THE SEAT KEEPS IS A MARK THE BOX CANNOT GIVE:
// the run's start alone lays it there, as it does come, the settings of the seat's
// that the box does not have ([Runner.pointSettings]).
func (OpenCode) readBoxPoint(ctx context.Context, box sandbox.Sandbox,
	ask sandbox.PointAsk, come []sandbox.HarnessMemoryFile) (sandbox.BoxPoint, error) {

	if kept, _, _ := openCodeKept(ask.Memory); len(kept) > 0 {
		return pointMarked(sandbox.PointPlugin, "the seat keeps a plugin of its own, which can compact the session or add "+
			"to it before the first request: "+words.And(kept)), nil
	}
	return openCodePointWithin(ctx, box, ask, come, openCodePointWait)
}

// openCodePointWithin is [OpenCode.readBoxPoint], the read ending in the box at
// wait.
func openCodePointWithin(ctx context.Context, box sandbox.Sandbox, ask sandbox.PointAsk,
	come []sandbox.HarnessMemoryFile, wait time.Duration) (sandbox.BoxPoint, error) {

	if provider, _ := sandbox.ModelProvider(ask.Model); provider == "" {
		return pointMarked(sandbox.PointNoModel, fmt.Sprintf("the launch's model %q names no provider",
			ask.Model)), nil
	}
	if ask.Release != "" {
		if point, marked := releaseMarked(ask.Release, ask.Writer); marked {
			return point, nil
		}
	}
	paths := PathsFor(box)
	dir := paths.OpenCodePoint()
	version := ""
	if ask.Release == "" {
		var err error
		if version, err = releaseAsk(ctx, OpenCode{}, paths, OpenCode{}.VersionCommand()); err != nil {
			return sandbox.BoxPoint{}, err
		}
	}
	script := openCodePointScript(paths, dir, version, openCodePointTimes())
	res, err := box.Exec(ctx, sandbox.BoundedInBox(shellword.Login(script), wait),
		sandbox.ExecOptions{Env: ask.Env, TimeoutSec: openCodePointWait.Seconds()})
	defer clearPointAnswers(ctx, box, dir)
	if err != nil {
		return sandbox.BoxPoint{}, fmt.Errorf("executor: reading the box's OpenCode point: %w", err)
	}
	if res.ExitCode != 0 {
		return pointMarked(sandbox.PointUnread, fmt.Sprintf("the read of the box's OpenCode point exited %d",
			res.ExitCode)), nil
	}
	listing, _ := shellword.LoginSaid(res.Stdout)
	answers := openCodeAnswers{release: ask.Release, listing: listing, paths: paths, come: come}
	files := []struct {
		name string
		into *[]byte
	}{{"models", &answers.models}, {"config", &answers.config}}
	if ask.Release == "" {
		files = append(files, struct {
			name string
			into *[]byte
		}{"version", &answers.version})
	}
	for _, f := range files {
		if *f.into, err = pointAnswer(ctx, box, dir+"/"+f.name); err != nil {
			return pointMarked(sandbox.PointUnread, fmt.Sprintf("the box's %s answer could not be read: %v",
				f.name, err)), nil
		}
	}
	return openCodePointOf(ask, answers), nil
}

// openCodePointScript is the one exec the read runs ([Runner.ReadBoxPoint]):
// the login imported where the box holds one, the release read by version
// ([releaseAsk]) where the launch has none, model.list and config.get each
// answered into a file by a server whose plugins have started
// ([openCodeStarted]), since they list a provider's models and 2.6.7's
// model.list does not wait for them, the plugin folders listed. Every line it
// prints is the read's ([readOpenCodeListing]), `end` last, after which a login
// profile may print as the shell ends.
func openCodePointScript(paths Paths, dir, version string, times openCodeTimes) string {
	q := shellword.Quote
	doc := q(paths.CredentialDocument())
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`PATH=%s:"$PATH"; export PATH`, q(paths.BinDir()))
	b.WriteString(openCodeQuiet())
	b.WriteString(openCodeOwnData(paths))
	before := fmt.Sprintf(`if [ -s %s ]; then opencode auth import --standalone < %s > /dev/null 2>&1; echo "status import $?"; fi`+"\n", doc, doc)
	if version != "" {
		before += version + ` > "$d/version" 2> /dev/null; echo "status version $?"` + "\n"
	}
	b.WriteString(openCodeStarted(paths, dir, times, openCodeFetchNone+before, openCodeAnyPlugin, ""))
	line(`if [ "$settled" = 0 ]; then`)
	for _, ask := range []struct{ operation, name string }{{"model.list", "models"}, {"config.get", "config"}} {
		line(`  bounded point %d - opencode api --server "$url" %s > "$d/%s" 2> /dev/null; echo "status %s $?"`,
			secs(times.call), ask.operation, ask.name, ask.name)
	}
	line(`fi`)
	line(`end "$spid"; spid=`)
	line(`%s`, openCodePluginFiles())
	line(`echo end; exit 0`)
	return b.String()
}

// openCodePointTimes is the waits the read's script runs at ([openCodeTimes]).
func openCodePointTimes() openCodeTimes {
	times := openCodeRunTimes()
	times.listen = openCodeSettleWait
	return times
}

// pointAnswer is the answer a read of a box's point left at file, held to
// [pointAnswerBytes].
func pointAnswer(ctx context.Context, box sandbox.Sandbox, file string) ([]byte, error) {
	body, err := box.OpenFile(ctx, file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(body, pointAnswerBytes+1))
	switch {
	case err != nil:
		return nil, err
	case len(raw) > pointAnswerBytes:
		return nil, fmt.Errorf("it is past %d bytes", pointAnswerBytes)
	}
	return raw, nil
}

// clearPointAnswers removes a read's answers from the box: OpenCode's config.get
// answers a document's `{env:…}` and `{file:…}` references resolved, Codex's
// config/read the credentials its layers hold, and Copilot's home holds its
// sign-in, which the box's agent should not find left lying in the work
// directory. A teardown, so on a context of its own ([context.WithoutCancel]);
// a removal that fails leaves them to the next read's, which starts by removing
// them.
func clearPointAnswers(ctx context.Context, box sandbox.Sandbox, dir string) {
	_, _ = box.Exec(context.WithoutCancel(ctx), clearLaunchFiles(PathsFor(box).WorkDir(), dir),
		sandbox.ExecOptions{TimeoutSec: pointCleanupWait.Seconds()})
}

// openCodeAnswers is what the read brought back: the box's release (the
// launch's, or the version answer), model.list's and config.get's answers,
// and the lines the script printed; and what config.get could not say, the
// settings that come with the run's start into the home of paths.
type openCodeAnswers struct {
	release        string
	version        []byte
	models, config []byte
	listing        string
	paths          Paths
	come           []sandbox.HarnessMemoryFile
}

// pointMarked is no point, for mark, why redacted.
func pointMarked(mark sandbox.PointMark, why string) sandbox.BoxPoint {
	return sandbox.BoxPoint{Mark: mark, Why: redact.Secrets(why)}
}

// pointRelease opens the line a harness's question prints of the box's release
// where the launch had none, by [pointReleaseShell].
const pointRelease = "release "

// pointReleaseShell prints that line of what command, its `--version`, prints.
func pointReleaseShell(command string) string {
	return fmt.Sprintf(`printf '%s%%s\n' "$(%s 2> /dev/null | tr '\n' ' ')"`, pointRelease, command)
}

// releaseMarked is no point where release is none this build reads, or one that
// does not continue writer's session ([OpenCode.releases]).
func releaseMarked(release, writer string) (sandbox.BoxPoint, bool) {
	release, writer = strings.TrimSpace(release), strings.TrimSpace(writer)
	rule := OpenCode{}.releases()
	if ok, why := rule.inPlace(release); !ok {
		return pointMarked(sandbox.PointRelease, why), true
	}
	if ok, why := rule.continues(release, writer); !ok {
		return pointMarked(sandbox.PointPair, why), true
	}
	return sandbox.BoxPoint{}, false
}

// openCodePointOf decides the point from what the read brought back, for the
// launch's model: every mark it finds, the first of [sandbox.PointMarks] kept;
// else the point by the box's release's rule, or Never where compaction is
// off.
func openCodePointOf(ask sandbox.PointAsk, a openCodeAnswers) sandbox.BoxPoint {
	release := strings.TrimSpace(a.release)
	if release == "" {
		release = releaseOf(string(a.version))
	}
	if point, marked := releaseMarked(release, ask.Writer); marked {
		return point
	}
	listing, err := readOpenCodeListing(a.listing)
	if err != nil {
		return pointMarked(sandbox.PointUnread, "the read's own lines did not read: "+err.Error())
	}
	if why := listing.failed(); why != "" {
		return pointMarked(sandbox.PointUnread, why)
	}
	docs, err := readOpenCodeDocuments(a.config, a.paths, a.come)
	if err != nil {
		return pointMarked(sandbox.PointUnread, "the box's config.get answer did not read: "+err.Error())
	}
	models, err := readOpenCodeModels(a.models)
	if err != nil {
		return pointMarked(sandbox.PointUnread, "the box's model.list answer did not read: "+err.Error())
	}
	provider, model := sandbox.ModelProvider(ask.Model)
	found := map[sandbox.PointMark]string{}
	mark := func(m sandbox.PointMark, why string) {
		if _, ok := found[m]; !ok {
			found[m] = why
		}
	}
	point := sandbox.BoxPoint{Release: release, Anchor: provider}
	point.Plugins = slices.Concat(docs.plugins, listing.plugins)
	if len(point.Plugins) > 0 {
		mark(sandbox.PointPlugin, "the box loads a plugin other than the engine's own, which can compact the "+
			"session or add to it before the first request: "+words.And(point.Plugins))
	}
	for _, dir := range docs.directories {
		if !listing.dirs[path.Clean(dir)] {
			mark(sandbox.PointPlugin, "the box reads a configuration directory the read did not list for "+
				"plugins: "+dir)
		}
	}
	if docs.contextManagement[provider] {
		mark(sandbox.PointContextManagement, "a box document sets "+provider+"'s contextManagement option, "+
			"which edits the conversation server-side")
	}
	if provider == "" {
		mark(sandbox.PointNoModel, fmt.Sprintf("the launch's model %q names no provider", ask.Model))
	}
	record, listed := models[openCodeModelKey{provider, model}]
	switch {
	case provider == "":
	case !listed:
		mark(sandbox.PointAbsent, fmt.Sprintf("the box's catalog lists no %s/%s", provider, model))
	case record.Compaction.Type == "native":
		mark(sandbox.PointNative, fmt.Sprintf("%s/%s compacts natively, by its provider's own rule",
			provider, model))
	case record.contextManagement:
		mark(sandbox.PointContextManagement, fmt.Sprintf("%s/%s's settings carry the contextManagement "+
			"option, which edits the conversation server-side", provider, model))
	}
	auto := docs.auto == nil || *docs.auto
	limit := record.limit()
	if listed && auto {
		switch {
		case !docs.statesLimit(provider, model, record):
			mark(sandbox.PointDefaulted, fmt.Sprintf("nothing states %s/%s's limit, so OpenCode holds it to "+
				"its default of 200,000 tokens, which may not be its server's window", provider, model))
		case limit <= 0:
			mark(sandbox.PointNoLimit, fmt.Sprintf("%s/%s's limit reads as zero with compaction on: only its "+
				"provider's refusal compacts it", provider, model))
		}
	}
	for _, m := range sandbox.PointMarks {
		if why, ok := found[m]; ok {
			point.Mark, point.Why = m, redact.Secrets(why)
			return point
		}
	}
	if !auto {
		point.Never = true
	} else if point.Tokens, err = openCodePointAt(limit, docs.buffer); err != nil {
		return pointMarked(sandbox.PointUnread, "the box's compaction buffer did not read: "+err.Error())
	}
	return point
}

// openCodePointAt is the point OpenCode compacts at for a model of limit L
// (above zero) under buffer, nil where no document sets one: L less a buffer
// below L, a `"N%"` buffer read as round(L·N/100); else L less the larger of
// [openCodeShare] of L and [openCodeShareFloor] once L is twice it.
func openCodePointAt(limit int64, buffer json.RawMessage) (int64, error) {
	if buffer != nil {
		held, err := openCodeBufferOf(limit, buffer)
		if err != nil {
			return 0, err
		}
		if held < limit {
			return limit - held, nil
		}
	}
	floor := int64(0)
	if limit >= 2*openCodeShareFloor {
		floor = openCodeShareFloor
	}
	return limit - max(int64(math.Floor(float64(limit)*openCodeShare)), floor), nil
}

// openCodeBufferOf is the tokens a buffer holds back from a limit of L: an
// integer, or a `"N%"` of L rounded half up as JavaScript's Math.round does.
// Anything else does not read, since a release whose schema refuses it starts
// no run on it.
func openCodeBufferOf(limit int64, raw json.RawMessage) (int64, error) {
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("a buffer of %d tokens", n)
		}
		return n, nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, fmt.Errorf("the buffer %s is no integer this release takes", raw)
	}
	digits, percent := strings.CutSuffix(text, "%")
	share, err := strconv.ParseFloat(digits, 64)
	if !percent || err != nil || share < 0 || math.IsInf(share, 0) || math.IsNaN(share) {
		return 0, fmt.Errorf("the buffer %q is no share of the limit", text)
	}
	return int64(math.Floor(float64(limit)*share/100 + 0.5)), nil
}

// openCodeListing is the lines a question's script printed ([openCodePointScript],
// [openCodeAskedScript]).
type openCodeListing struct {
	statuses map[string]int
	dirs     map[string]bool
	plugins  []string
	// left is the OPENCODE_DB the run does not get ([openCodeOwnData]), and said what a
	// server or a call that failed printed.
	left, said string
	whole      bool // the script ran to its end
}

// readOpenCodeListing reads the script's lines; one it does not know does not
// read, since a path printed with a newline in it says nothing whole.
func readOpenCodeListing(text string) (openCodeListing, error) {
	l := openCodeListing{statuses: map[string]int{}, dirs: map[string]bool{}}
	for text != "" {
		var line string
		line, text, _ = strings.Cut(text, "\n")
		key, value, _ := strings.Cut(line, " ")
		switch key {
		case "status":
			name, code, _ := strings.Cut(value, " ")
			n, err := strconv.Atoi(code)
			if err != nil {
				return l, fmt.Errorf("a status %q", value)
			}
			l.statuses[name] = n
		case "dir":
			l.dirs[path.Clean(value)] = true
		case "plugin":
			l.plugins = append(l.plugins, value)
		case "left":
			l.left = value
		case "said":
			l.said = value
		case "end":
			l.whole = true
			return l, nil
		case "":
		default:
			return l, fmt.Errorf("a line %q", firstLine(line, transcriptDetailLimit))
		}
	}
	return l, nil
}

// failed is why a step of the read failed, "" where none did: the login
// refused, the release not answered, the plugins not started in time, or the
// catalog or the documents not answered.
func (l openCodeListing) failed() string {
	for _, step := range []string{"import", "version", "plugins", "models", "config"} {
		if code, ok := l.statuses[step]; ok && code != 0 {
			return fmt.Sprintf("the box's OpenCode failed its %s with exit %d", step, code)
		}
	}
	for _, step := range []string{"models", "config"} {
		if _, ok := l.statuses[step]; !ok {
			return "the read did not say its " + step + " step ran"
		}
	}
	return ""
}

// openCodeDocuments is what the read keeps of config.get's documents, each
// read for the keys the point is decided by and dropped: never a value a
// document's reference resolved.
type openCodeDocuments struct {
	// limits and releaseDates say, by provider and model, whether some
	// document states its limit, and its release date.
	limits, releaseDates map[openCodeModelKey]bool
	// auto and buffer are each the highest document's that sets it; nil
	// where none does, so compaction is on and the release's share holds.
	auto   *bool
	buffer json.RawMessage
	// plugins is every plugin a document adds, by package or name.
	plugins []string
	// directories is every configuration directory config.get names.
	directories []string
	// contextManagement is every provider a document sets the option on.
	contextManagement map[string]bool
}

// openCodeModelKey names a model as OpenCode lists it.
type openCodeModelKey struct{ provider, model string }

// openCodeDocument is one entry of config.get's answer.
type openCodeDocument struct {
	Type string                     `json:"type"`
	Path string                     `json:"path"`
	Info map[string]json.RawMessage `json:"info"`
}

// openCodeComing is docs, lowest first, and come among them: each file's settings over what the box has of that file, and
// under every one OpenCode ranks over it ([openCodeSettingsStored]), a run's own configuration, which has no path, and a
// managed file above that among them (measured, both).
func openCodeComing(docs []openCodeDocument, paths Paths, come []sandbox.HarnessMemoryFile) []openCodeDocument {
	for _, f := range come {
		its, at := slices.Index(openCodeSettingsStored, f.Path), len(docs)
		for i, d := range slices.Backward(docs) {
			rank := slices.IndexFunc(openCodeSettingsStored, func(stored string) bool {
				return paths.kept(d.Path) == paths.kept(paths.Home+"/"+stored)
			})
			if rank >= 0 && rank <= its {
				at = i + 1
				break
			}
			if rank > its || at == len(docs) && d.Type == "document" && d.Path == "" {
				at = i
			}
		}
		docs = slices.Insert(docs, at, openCodeDocument{Type: "document", Path: paths.Home + "/" + f.Path,
			Info: openCodeMovesToday(f.Content)})
	}
	return docs
}

// readOpenCodeDocuments reads config.get's answer, lowest document first, as it will be once come is there.
func readOpenCodeDocuments(raw []byte, paths Paths, come []sandbox.HarnessMemoryFile) (openCodeDocuments, error) {
	var entries []openCodeDocument
	if err := strictJSON(raw, &entries); err != nil {
		return openCodeDocuments{}, err
	}
	d := openCodeDocuments{limits: map[openCodeModelKey]bool{}, releaseDates: map[openCodeModelKey]bool{},
		contextManagement: map[string]bool{}}
	for _, e := range openCodeComing(entries, paths, come) {
		switch e.Type {
		case "directory":
			d.directories = append(d.directories, e.Path)
			continue
		case "document":
		default:
			return d, fmt.Errorf("an entry of type %q", e.Type)
		}
		if err := d.read(e.Info); err != nil {
			return d, err
		}
	}
	return d, nil
}

// read reads one document's keys into d, over what a lower one set.
func (d *openCodeDocuments) read(info map[string]json.RawMessage) error {
	if raw, ok := info["compaction"]; ok {
		var c struct {
			Auto   *bool           `json:"auto"`
			Buffer json.RawMessage `json:"buffer"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			return fmt.Errorf("compaction: %w", err)
		}
		if c.Auto != nil {
			d.auto = c.Auto
		}
		if c.Buffer != nil && !bytes.Equal(c.Buffer, []byte("null")) {
			d.buffer = c.Buffer
		}
	}
	for _, key := range []string{"plugins", "plugin"} {
		raw, ok := info[key]
		if !ok {
			continue
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		for _, entry := range entries {
			name, out, err := openCodePluginNamed(entry)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			if !out { // what takes one out adds nothing the box would run
				d.plugins = append(d.plugins, name)
			}
		}
	}
	raw, ok := info["providers"]
	if !ok {
		return nil
	}
	var providers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &providers); err != nil {
		return fmt.Errorf("providers: %w", err)
	}
	for provider, raw := range providers {
		if holdsKey(raw, "contextManagement") {
			d.contextManagement[provider] = true
		}
		var p struct {
			Models map[string]struct {
				Limit       map[string]json.RawMessage `json:"limit"`
				ReleaseDate json.RawMessage            `json:"releaseDate"`
			} `json:"models"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return fmt.Errorf("providers.%s: %w", provider, err)
		}
		for model, m := range p.Models {
			key := openCodeModelKey{provider, model}
			if m.Limit["context"] != nil || m.Limit["input"] != nil {
				d.limits[key] = true
			}
			if m.ReleaseDate != nil {
				d.releaseDates[key] = true
			}
		}
	}
	return nil
}

// cmpOr is the first of values that is not "".
func cmpOr(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// openCodePluginNamed is what raw, an entry of a document's `plugins`, names: a
// package, a path or a plugin's id, and whether it takes that one out, as a text that
// begins with `-` does and an object's `package` never does (measured on 2.3.2 and 2.7.0).
func openCodePluginNamed(raw json.RawMessage) (name string, out bool, err error) {
	if json.Unmarshal(raw, &name) == nil {
		name, out = strings.CutPrefix(name, "-")
		return name, out, nil
	}
	var with struct {
		Package *string `json:"package"`
		Name    string  `json:"name"`
	}
	if err = json.Unmarshal(raw, &with); with.Package != nil {
		return *with.Package, false, err
	}
	return cmpOr(with.Name, "a plugin it names by no package"), false, err
}

// statesLimit reports whether model's limit is stated rather than OpenCode's
// default: a document states it, or the catalog does, which its record's
// release time says where no document set that time.
func (d openCodeDocuments) statesLimit(provider, model string, record openCodeModel) bool {
	key := openCodeModelKey{provider, model}
	switch {
	case d.limits[key]:
		return true
	case record.Time.Released > 0 && !d.releaseDates[key]:
		return true
	}
	return false
}

// openCodeModel is what the read keeps of one model.list record.
type openCodeModel struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Limit      struct {
		Context int64 `json:"context"`
		Input   int64 `json:"input"`
	} `json:"limit"`
	Time struct {
		Released float64 `json:"released"`
	} `json:"time"`
	Compaction struct {
		Type string `json:"type"`
	} `json:"compaction"`
	Settings json.RawMessage `json:"settings"`
	// contextManagement says the record's settings carry the option.
	contextManagement bool
}

// limit is the model's limit as OpenCode reads it: the smaller of its input
// and context limits where both are set, else its input limit, else its
// context limit.
func (m openCodeModel) limit() int64 {
	in, ctx := m.Limit.Input, m.Limit.Context
	if in > 0 && ctx > 0 {
		return min(in, ctx)
	}
	if in > 0 {
		return in
	}
	return ctx
}

// readOpenCodeModels reads model.list's answer, by provider and model.
func readOpenCodeModels(raw []byte) (map[openCodeModelKey]openCodeModel, error) {
	var answer struct {
		Data []openCodeModel `json:"data"`
	}
	if err := strictJSON(raw, &answer); err != nil {
		return nil, err
	}
	if answer.Data == nil {
		return nil, errors.New("it lists no models")
	}
	models := make(map[openCodeModelKey]openCodeModel, len(answer.Data))
	for _, m := range answer.Data {
		m.contextManagement = holdsKey(m.Settings, "contextManagement")
		m.Settings = nil
		models[openCodeModelKey{m.ProviderID, m.ID}] = m
	}
	return models, nil
}

// strictJSON decodes raw into v, one value and nothing after it.
func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("it runs on past its value")
	}
	return nil
}

// holdsKey reports whether raw, a JSON value, holds key as an object's key at
// any depth.
func holdsKey(raw json.RawMessage, key string) bool {
	if len(raw) == 0 {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			for k, inner := range v {
				if k == key || walk(inner) {
					return true
				}
			}
		case []any:
			for _, inner := range v {
				if walk(inner) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}
