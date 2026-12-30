package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/settingsfile"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet fleet set`: a change of one node's settings file, which the node judges, makes and restarts with, and `-keep` for
// one that stays only once somebody who got in with it says so. Any node takes either for any other, so it is a client of
// PATCH /fleet/settings/{node} and of POST …/keep (internal/api/settingschange.go). Where it names no node it is about what
// the whole fleet has one value of (fleetwide.go).

const fleetSetUsage = "usage: crewlet fleet set <node-id> <setting>=<value> … [<config.yaml>] [-check] [-now] [-force] [-wait] " +
	"[-api URL]\n" +
	"       crewlet fleet set <node-id> -keep [<config.yaml>] [-api URL]\n" +
	"       crewlet fleet set <setting>=<value> … [<config.yaml>] [-check] [-wait] [-api URL]\n" +
	"A size takes a unit, as stream.tracker_log_max_bytes=16GiB."

// settingsChangedView is its answer: a shape of this command's own, for [brokerView]'s reason.
type settingsChangedView struct {
	Changed bool `json:"changed"`
	Moves   []struct {
		Path   string          `json:"path"`
		Before json.RawMessage `json:"before"`
		After  json.RawMessage `json:"after"`
	} `json:"moves"`
	Files        string                  `json:"files"`
	Deletes      string                  `json:"deletes"`
	Warnings     []config.CheckedWarning `json:"warnings"`
	NeedsKeeping bool                    `json:"needs_keeping"`
	TriedBy      engine.SettingsTriedBy  `json:"tried_by"`
	Away         *awayNodeView           `json:"away"`
}

func fleetSet(environ config.Source, args []string, stdout, stderr io.Writer) error {
	node, rest := splitSubject(args)
	if givesSetting(node) {
		node, rest = "", args
	}
	var settings, others []string
	for i, arg := range rest {
		if strings.HasPrefix(arg, "-") {
			others = append(others, rest[i:]...)
			break
		}
		if givesSetting(arg) {
			settings = append(settings, arg)
		} else {
			others = append(others, arg)
		}
	}
	var check, now, force, wait, keep bool
	var typed *flag.FlagSet
	client, err := nodeClientFor(environ, others, "fleet set", stderr, func(fs *flag.FlagSet) {
		typed = fs
		fs.BoolVar(&check, "check", false, "say what the change would do, and make nothing of it")
		fs.BoolVar(&now, "now", false, "don't wait for the work the node runs: "+orderFlags[engine.NodeRestart].now)
		fs.BoolVar(&force, "force", false, "go although another node is away, the fleet's broker or the company needs "+
			"this one, or its copies of some streams may be the last whole ones. Never with settings that it wouldn't start with")
		fs.BoolVar(&wait, "wait", false, "wait until the node is back, and say whether it kept the change. One that "+
			"somebody who gets in has to have it keep, this does. Without a node, until the whole fleet has it")
		fs.BoolVar(&keep, "keep", false, "have the node keep the change that it is at work with and would go back from")
	})
	switch {
	case typed != nil && slices.ContainsFunc(typed.Args(), givesSetting):
		return errors.New("give every setting before the flags")
	case err != nil:
		return err
	case keep && (len(settings) > 0 || check || now || force || wait):
		return errors.New("-keep is about the change that the node is at work with already: give no setting beside it, and " +
			"none of the other flags")
	case keep && node != "":
		return keepSettings(context.Background(), client, node, stdout, stderr)
	case keep:
		fmt.Fprintln(stderr, fleetSetUsage)
		return errUnnamedNode
	case len(settings) == 0 && node == "":
		fmt.Fprintln(stderr, fleetSetUsage)
		return errors.New("name a node and at least one setting, or a setting that the whole fleet has one value of: " +
			"`crewlet fleet settings` lists those")
	case len(settings) == 0:
		fmt.Fprintln(stderr, fleetSetUsage)
		return errors.New("give at least one setting, as `node.max_concurrent=4`: `crewlet fleet settings " + node +
			" -all` lists them")
	case node == "" && (now || force):
		return errors.New("-now and -force are for a node that restarts, and what the whole fleet has one value of takes no " +
			"restart: leave them out, or name the node")
	case node == "":
		return setFleetWide(client, settings, check, wait, stdout, stderr)
	}
	patch, err := patchOf(settings)
	if err != nil {
		return err
	}
	says, err := changeSettings(client, node, patch, map[string]bool{authz.DryRunQuery: check, "now": now, "force": force})
	if err != nil {
		if refused, _ := errors.AsType[*nodeRefusal](err); refused != nil && refused.Change != nil {
			fmt.Fprintln(stdout, byHand(node, refused.Change))
		}
		var lost noAnswer
		if !check && errors.As(err, &lost) {
			fmt.Fprintf(stderr, "No answer came, so whether %s changes its settings is unknown: `crewlet fleet settings %s` "+
				"says.\n", node, node)
		}
		return err
	}
	if !says.Changed {
		fmt.Fprintf(stdout, "%s has that already, so nothing changes.\n", node)
		return nil
	}
	if err = renderSettingsChange(stdout, says, "its default"); err != nil {
		return err
	}
	if check || says.Away == nil {
		fmt.Fprintf(stdout, "%s would %s.%s\n", node, says.tries(), says.keeping(node, false))
		return nil
	}
	stays := says.TriedBy == engine.TriedByNextStart
	fmt.Fprintf(stdout, "%s %s.%s\n", node, says.does(node), says.keeping(node, wait && !stays))
	says.Away.warns(stdout, "")
	switch {
	case !wait:
		return nil
	case stays:
		return fmt.Errorf("%s stays stopped, so nothing tries the change yet. Start it, and wait for that one: "+
			"crewlet fleet start %s -wait", node, node)
	}
	return followChange(context.Background(), client, says, followEvery, stdout)
}

// tries is what a node that was only asked would do with the change.
func (v settingsChangedView) tries() string {
	switch v.TriedBy {
	case engine.TriedByStart:
		return "change that and start its engine with it"
	case engine.TriedByNextStart:
		return "change that, stay stopped, and try it once it is started"
	}
	return "change that and restart"
}

// does is what node does since it made the change.
func (v settingsChangedView) does(node string) string {
	if v.TriedBy == engine.TriedByNextStart {
		return v.Away.doing() + ", and tries the change once it is started: crewlet fleet start " + node
	}
	return v.Away.doing()
}

// keeping is what has node keep the change, after what it does now. waits is that this command follows it.
func (v settingsChangedView) keeping(node string, waits bool) string {
	const word = " The change may keep everybody out, and no other node is known to take requests. So once it is at work " +
		"with that it goes back to what it had, unless "
	switch {
	case v.NeedsKeeping && waits:
		return word + "this command still gets in."
	case v.NeedsKeeping:
		return fmt.Sprintf(word+"somebody who gets in has it keep the change within %.0f minutes: crewlet fleet set %s -keep",
			engine.NodeReturnWait().Minutes(), node)
	case v.Away == nil:
		return ""
	}
	const stays = " It keeps the change once it is at work with it, and otherwise goes back to what it had"
	if waits {
		return stays + "."
	}
	return stays + ": crewlet fleet settings " + node + " says which."
}

// movesTo is where the API that base names is once the change has its node listen on another port, and empty where it stays:
// a base without that port goes through something in front of the node, or names another one.
func (v settingsChangedView) movesTo(base string) string {
	at, err := url.Parse(base)
	if err != nil {
		return ""
	}
	for _, move := range v.Moves {
		if port, err := strconv.Atoi(string(move.After)); err == nil && move.Path == "api.port" && string(move.Before) == at.Port() {
			at.Host = net.JoinHostPort(at.Hostname(), strconv.Itoa(port))
			return at.String()
		}
	}
	return ""
}

// keepSettings has node keep the change of its settings that it is at work with.
func keepSettings(ctx context.Context, client *nodeClient, node string, stdout, stderr io.Writer) error {
	kept, err := keptSettings(ctx, client, node)
	if err != nil {
		var lost noAnswer
		if errors.As(err, &lost) {
			fmt.Fprintf(stderr, "No answer came, so whether %s keeps it is unknown. Asking again is safe.\n", node)
		}
		return err
	}
	fmt.Fprintf(stdout, "%s keeps its change of %s.\n", node, words.And(settingPaths(kept.Settings)))
	return nil
}

// keptSettings is the change that node keeps from here on.
func keptSettings(ctx context.Context, client *nodeClient, node string) (*nodeSettingsChange, error) {
	var says struct {
		Change nodeSettingsChange `json:"change"`
	}
	err := client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).post(ctx,
		"/fleet/settings/"+url.PathEscape(node)+"/keep", &says)
	return &says.Change, err
}

// givesSetting reports whether arg is one, `<setting>=<value>`, and no flag.
func givesSetting(arg string) bool { return !strings.HasPrefix(arg, "-") && strings.Contains(arg, "=") }

// patchOf is settings as the change that gives them: a JSON merge patch (RFC 7396) of a node's file. WHAT READS AS JSON IS
// SENT AS THAT, so a null takes the setting out of the file, a size as its bytes, and anything else as the text it is, as is
// whatever a setting that is a text is given without quotes: a bucket may be called 2026. A number of bytes in another unit is
// none of these, and the node would only say that it wants a number.
func patchOf(settings []string) (map[string]any, error) {
	patch, texts := map[string]any{}, map[string]bool{}
	for _, s := range config.Settings() {
		texts[s.Path] = s.Type == config.SettingString
	}
	for _, setting := range settings {
		path, text, _ := strings.Cut(setting, "=")
		var value any = text
		switch bytes, is := sizeOf(path, text); {
		case is:
			value = bytes
		case json.Valid([]byte(text)) && (!texts[path] || text == "null" || text[0] == '"'):
			value = json.RawMessage(text)
		case config.CountsBytes(path) && text != "" && text[0] >= '0' && text[0] <= '9':
			return nil, fmt.Errorf("%s can't be %q: give a size in KiB, MiB, GiB or TiB, as 16GiB, or as its number of bytes", path, text)
		}
		at, names := patch, strings.Split(path, ".")
		for i, name := range names {
			held, given := at[name]
			under, block := held.(map[string]any)
			switch last := i == len(names)-1; {
			case name == "":
				return nil, fmt.Errorf("%q names no setting: give its path in the node's file, as `node.max_concurrent`", path)
			case given && (last || !block):
				return nil, fmt.Errorf("%s is given twice", strings.Join(names[:i+1], "."))
			case last:
				at[name] = value
			case !given:
				under = map[string]any{}
				at[name] = under
			}
			at = under
		}
	}
	return patch, nil
}

// changeSettings asks node, through whichever one client reaches, to change its settings as patch says, or without a node
// has those of the whole fleet changed.
func changeSettings(client *nodeClient, node string, patch map[string]any, asks map[string]bool) (settingsChangedView, error) {
	var says settingsChangedView
	body, err := json.Marshal(map[string]any{"settings": patch})
	if err != nil {
		return says, fmt.Errorf("encode the change: %w", err)
	}
	path, query := "/fleet/settings", url.Values{}
	if node != "" {
		path += "/" + url.PathEscape(node)
		query.Set("confirm", node) // For the reason that an order's is typed once.
	}
	for name, set := range asks {
		if set {
			query.Set(name, "true")
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	err = client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).send(context.Background(), http.MethodPatch, path, nil,
		body, &says)
	return says, err
}

// renderSettingsChange prints what comes to hold something else, what becomes of the company's files by it, what goes for
// good and the warnings it brings. none is what one that isn't given is said to be.
func renderSettingsChange(w io.Writer, says settingsChangedView, none string) error {
	value := func(path string, held json.RawMessage) string {
		if held == nil {
			return none
		}
		return sizeSaid(path, settingText(held))
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "SETTING\tWAS\tIS")
	for _, move := range says.Moves {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", move.Path, value(move.Path, move.Before), value(move.Path, move.After))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w)
	for _, comes := range []string{says.Files, says.Deletes} {
		if comes != "" {
			fmt.Fprintln(w, comes)
		}
	}
	for _, warning := range says.Warnings {
		if warning.Introduced {
			fmt.Fprintln(w, warningLine(warning.Warning))
		}
	}
	return nil
}

// byHand is a change that its node didn't make, for a person to make in the file.
func byHand(node string, change *config.HandChange) string {
	var said []string
	if change.Give != "" {
		said = append(said, "Have the settings file of "+node+" hold this:\n\n"+change.Give)
	}
	if len(change.Remove) > 0 {
		said = append(said, "Take out of the settings file of "+node+": "+words.And(settingPaths(change.Remove))+".\n")
	}
	return strings.Join(said, "\n")
}

// followChange is [followOrder] for a change of the node's settings, which the node may be back without: it says what came
// of the change, and fails where the node didn't keep it. ONE THAT WAITS FOR SOMEBODY WHO GETS IN it has the node keep, since
// that is what this command just did.
func followChange(ctx context.Context, client *nodeClient, says settingsChangedView, every time.Duration, stdout io.Writer) error {
	node, asked := says.Away.Node, client.base
	if moved := says.movesTo(asked); moved != "" {
		client.moved = func() string {
			if client.base == asked {
				return moved
			}
			return asked
		}
	}
	if err := followOrder(ctx, client, engine.NodeRestart, *says.Away, every, stdout); err != nil {
		after := "Where the change keeps it from getting to work, it goes back to what it had by itself: `crewlet fleet settings " +
			node + "` says what came of it"
		if says.NeedsKeeping {
			after = "It goes back to what it had by itself, unless somebody who gets in has it keep the change: `crewlet fleet set " +
				node + " -keep`"
		}
		// WHERE THE OLD SETTINGS FAIL AS WELL, what the node says is why those do, and not what the change failed at.
		if is, unread := changeOf(ctx, client, node); unread == nil && is != nil && is.settled() {
			after = is.became(node)
		}
		return fmt.Errorf("%w\n  %s", err, after)
	}
	tick, back := time.NewTicker(every), time.Now()
	defer tick.Stop()
	for {
		is, err := changeOf(ctx, client, node)
		if err == nil && is != nil && is.waits() {
			is, err = keptSettings(ctx, client, node)
		}
		client.movesOn(ctx, node, err)
		switch {
		case err != nil && !comesBack(err):
			return err
		case err == nil && is == nil:
			return fmt.Errorf("%s says nothing of the change any more", node)
		case err == nil && is.State == settingsfile.ChangeKept:
			fmt.Fprintln(stdout, is.became(node))
			if client.base != asked {
				fmt.Fprintf(stdout, "It answers at %s now.\n", client.base)
			}
			return nil
		case err == nil && is.settled():
			return errors.New(is.became(node))
		case time.Since(back) > engine.NodeReturnWait():
			return fmt.Errorf("%s is back, and doesn't say what came of the change", node)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// changeOf is what node says of the last change of its settings, nil where there is none.
func changeOf(ctx context.Context, client *nodeClient, node string) (*nodeSettingsChange, error) {
	var now nodeSettingsView
	err := client.patiently(engine.NodeOrderWait()+nodeRequestTimeout).get(ctx,
		"/fleet/settings/"+url.PathEscape(node)+"?defaults=false", &now)
	return now.Change, err
}
