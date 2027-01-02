package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/api/modulesapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	moduleasks "github.com/crewlet/crewlet/internal/module/asks"
	modulehost "github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet module`: writing an integration, and installing one.
//
// `pack` and `push` are the author's and reach no node. The others go through a
// running node, since what a company installed is in its settings, and a file on
// somebody's laptop means nothing to a fleet until a node has it.

const (
	registryUserEnv  = "CREWLET_REGISTRY_USER"
	registryTokenEnv = "CREWLET_REGISTRY_TOKEN"
	catalogKeyEnv    = "CREWLET_CATALOG_SIGNING_KEY"
)

const moduleUsage = `crewlet module: integrations from outside the engine

Usage:
  crewlet module list                      What this company installed
  crewlet module add NAME                  Install one from the catalog, or update it
  crewlet module add ADDRESS[:VERSION]     Install one from a public registry, or update it
  crewlet module add FILE                  Install one from a package file
  crewlet module remove NAME               Remove one
  crewlet module pack DIR [-o FILE]        Write a module's folder as one package file
  crewlet module try DIR TOOL              Show what one call of a tool would send; sends nothing
  crewlet module try DIR -delivery FILE    Show whom a recorded delivery would wake; keeps nothing
  crewlet module push FILE|DIR ADDRESS     Publish a module to a registry, under its version;
                                           with -check, only say whether it could be
  crewlet module catalog DIR               Check every version that a catalog's folder lists
  crewlet module catalog DIR -unsigned     Write its list, unsigned, to the standard output
  crewlet module catalog DIR ADDRESS -list FILE
                                           Sign that list and publish it

Flags of list, add and remove:
  -config PATH   Tier A config of the node to ask (default ./crewlet.yaml)
  -api URL       The node's API, where this machine holds no config of it
  -name NAME     add: the name to connect it by, instead of its own
  -yes           add, remove: don't ask

Flags of catalog:
  -since ADDRESS   -unsigned: take over from the list published there, and read what is new
  -list FILE       ADDRESS: the list to sign, which -unsigned wrote; no package is opened
  -all-of NAME     refuse a list without every version of this publisher's

add prints what the module asks for, and asks before it changes the company's
settings. The node's token comes from ` + apiTokenEnv + `. push signs in to the
registry with ` + registryUserEnv + ` and ` + registryTokenEnv + `, and so does catalog, which
signs with ` + catalogKeyEnv + `.
`

func runModule(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	sub, rest := splitSubject(args)
	switch sub {
	case "list":
		return moduleList(environ, rest, stdout, stderr)
	case "add":
		return moduleAdd(environ, rest, stdin, stdout, stderr)
	case "remove":
		return moduleRemove(environ, rest, stdin, stdout, stderr)
	case "pack":
		return modulePack(rest, stdout, stderr)
	case "try":
		return moduleTry(rest, stdout, stderr)
	case "push":
		return modulePush(environ, rest, stdout, stderr)
	case "catalog":
		return moduleCatalog(environ, rest, stdout, stderr)
	case "", "help":
		fmt.Fprint(stderr, moduleUsage)
		return flag.ErrHelp
	default:
		fmt.Fprint(stderr, moduleUsage)
		return fmt.Errorf("unknown module command %q", sub)
	}
}

// moduleWait is how long a node may take over a package: to fetch the largest
// one from its registry, and to keep it.
const moduleWait = 4 * time.Minute

func moduleList(environ config.Source, args []string, stdout, stderr io.Writer) error {
	client, err := nodeClientFor(environ, args, "module list", stderr, nil)
	if err != nil {
		return err
	}
	var installed modulesapi.Installed
	if err := client.get(context.Background(), "/modules", &installed); err != nil {
		return err
	}
	if len(installed.Modules) == 0 {
		fmt.Fprintln(stdout, "This company installed no module.")
		return nil
	}
	table := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tVERSION\tTITLE\tFROM")
	for _, m := range installed.Modules {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", m.Name, m.Version, m.Title, cmp.Or(m.Source, "a file"))
	}
	return table.Flush()
}

func moduleAdd(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	from, args := splitSubject(args)
	if from == "" {
		return errors.New("name a module of the catalog, a module's address, such as ghcr.io/acme/crewlet-stripe, or its package file")
	}
	var name string
	var yes bool
	client, err := nodeClientFor(environ, args, "module add "+from, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&name, "name", "", "the name to connect it by, instead of its own")
		fs.BoolVar(&yes, "yes", false, "install it without asking")
	})
	if err != nil {
		return err
	}
	ctx := context.Background()
	offer, err := offered(ctx, client.patiently(moduleWait), from, name)
	if err != nil {
		return err
	}
	m, was := offer.Module, offer.Installed
	name = m.Name
	if was != nil && was.Digest == m.Digest && was.Source == m.Source {
		fmt.Fprintf(stdout, "%s %s is already installed as %s.\n", m.Title, m.Version, name)
		return nil
	}
	describe(stdout, offer, name)
	question, summary := fmt.Sprintf("Install %s as %s?", m.Title, name), fmt.Sprintf("Install %s %s", m.Title, m.Version)
	if was != nil {
		question = fmt.Sprintf("Change %s from %s to %s?", name, was.Version, m.Version)
		summary = fmt.Sprintf("Change %s from %s to %s", name, was.Version, m.Version)
	}
	// AN UPDATE THAT CAN DO NOTHING NEW was asked for by running this. One
	// from another place is another publisher's, whatever it asks for, and one
	// that drops an answer or stops the module until somebody answers is a
	// decision too.
	known := was != nil && offer.New.None() && was.Source == m.Source && len(offer.Stale)+len(offer.Needed) == 0
	if err := agree(stdin, stdout, question, yes || known); err != nil {
		return err
	}
	// NULL REMOVES A KEY in a merge patch, so a file's module doesn't keep the
	// address of the one it replaces.
	entry := map[string]any{"source": nil, "version": m.Version, "digest": m.Digest}
	if m.Source != "" {
		entry["source"] = m.Source
	}
	if err := changeModules(ctx, client, name, entry, offer.Stale, summary); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %s is installed as %s.\n", m.Title, m.Version, name)
	return nil
}

// offered has the node look at what from names, a file here, an address, or, as
// one word, a module of the catalog, to be installed under the name as, or under
// its own.
func offered(ctx context.Context, client *nodeClient, from, as string) (modulesapi.Offer, error) {
	var offer modulesapi.Offer
	info, err := os.Stat(from)
	switch {
	case !strings.Contains(from, "/") && (err != nil || info.IsDir()):
		return offer, client.sendKeyed(ctx, http.MethodPost, "/modules/look", "", map[string]string{"name": from, "as": as}, &offer)
	case err == nil && info.IsDir():
		return offer, fmt.Errorf("%s is a folder; pack it first with `crewlet module pack %s`", from, from)
	case err == nil:
		archive, err := os.ReadFile(from)
		if err != nil {
			return offer, err
		}
		if _, _, err := pack.Open(archive); err != nil {
			return offer, fmt.Errorf("%s: %w", from, err)
		}
		return offer, client.send(ctx, http.MethodPost, "/modules?"+url.Values{"as": {as}}.Encode(), nil, archive, &offer)
	}
	if _, err := registry.ParsePinned(from); err != nil {
		return offer, fmt.Errorf("there is no file %s here, and as an address %w", from, err)
	}
	return offer, client.sendKeyed(ctx, http.MethodPost, "/modules/look", "", map[string]string{"address": from, "as": as}, &offer)
}

func installedAs(ctx context.Context, client *nodeClient, name string) (*modulesapi.Module, error) {
	var installed modulesapi.Installed
	if err := client.get(ctx, "/modules", &installed); err != nil {
		return nil, err
	}
	for _, m := range installed.Modules {
		if m.Name == name {
			return &m, nil
		}
	}
	return nil, nil
}

// describe prints the module, and what it asks for that the company has not
// agreed to yet.
func describe(w io.Writer, offer modulesapi.Offer, name string) {
	m, now := offer.Module, offer.New
	fmt.Fprintf(w, "%s %s: %s\nFrom %s\n%s\n", m.Title, m.Version, m.Summary, cmp.Or(m.Source, "a file"), m.Digest)
	switch by := offer.Publisher; {
	case by == nil:
		fmt.Fprintln(w, "The node can't read the catalog now, so nobody says who made it.")
	case *by == "":
		fmt.Fprintln(w, "It isn't in the catalog, so nobody says who made it.")
	default:
		fmt.Fprintf(w, "Made by %s\n", *by)
	}
	if offer.Installed != nil && now.None() {
		fmt.Fprintf(w, "\nIt asks for nothing that %s %s doesn't have already.\n", name, offer.Installed.Version)
	} else if offer.Installed != nil {
		fmt.Fprintf(w, "\nBeyond what %s %s has, it asks for:\n", name, offer.Installed.Version)
	}
	printAllAsks(w, m.Title, now)
	var reworded []string
	for _, r := range offer.Reworded {
		reworded = append(reworded, r.Of, "  was: "+strings.Join(r.Was, " / "), "  now: "+strings.Join(r.Now, " / "))
	}
	section(w, "Words that changed", reworded)
	section(w, "It no longer asks for these, whose answers are removed", answers(offer.Stale))
	section(w, "It doesn't work until somebody fills these in", answers(offer.Needed))
	fmt.Fprintln(w)
}

// printAllAsks prints what a module asks for, and then what each of its products does.
func printAllAsks(w io.Writer, title string, now moduleasks.Asks) {
	printAsks(w, title, now)
	for _, p := range now.Products {
		fmt.Fprintf(w, "\nIf you also connect %s (%s)\n", p.Title, p.Name)
		printAsks(w, p.Title, p.Asks)
	}
}

// section prints lines under a title, and nothing where there is none.
func section(w io.Writer, title string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", title)
	for _, line := range lines {
		// ONE LINE EACH, whatever breaks a module's own words have in its file.
		text := strings.TrimLeft(line, " ")
		fmt.Fprintf(w, "  %s%s\n", line[:len(line)-len(text)], strings.Join(strings.Fields(text), " "))
	}
}

// printAsks prints what a module asks for, or one of its products, whose own are not in it.
// title is what people call it.
func printAsks(w io.Writer, title string, now moduleasks.Asks) {
	says := func(line moduleasks.Line) string { return now.Says(line, title) }
	section(w, says(moduleasks.LineHosts), hostsSaid(now.Hosts))
	links := hostsSaid(now.Links)
	if len(links) > 0 {
		links = append(links, "Ask Crewlet may work on these sites in a person's browser, once they start it.")
	}
	section(w, says(moduleasks.LineLinks), links)
	var secrets, trips, writes, reads, checks, parts, events []string
	for _, s := range now.Secrets {
		whose := "the company's"
		if s.Agents {
			whose = "each agent's own"
		}
		if s.Optional {
			whose += ". It can be left out."
		}
		secrets = append(secrets, s.Label+", "+whose)
	}
	for _, t := range now.Tools {
		line := t.Name + ": " + t.About
		if said := t.Asks.Said(); said != "" {
			line += " " + said
		}
		if t.From != "" {
			line += " Only from the access " + t.From + " up."
		}
		if t.Writes {
			writes = append(writes, line)
		} else {
			reads = append(reads, line)
		}
	}
	section(w, "Holds these secrets", secrets)
	if s := now.SignIn; s != nil {
		lines := []string{s.Label + ", which allows"}
		for _, scope := range s.Scopes {
			lines = append(lines, "  "+scope)
		}
		if len(s.Scopes) == 0 {
			lines = []string{s.Label}
		}
		line := moduleasks.LineSignIn
		if s.Optional {
			line, lines = moduleasks.LineMaySignIn, append(lines, "Nobody has to. It does some of its work without.")
		}
		section(w, says(line), append(lines, "What is done there with it is done as that person."))
	}
	if p := now.People; p != nil {
		people := []string{p.Label}
		if p.Mention != "" {
			people = append(people, "Agents name them there as "+p.Mention)
		}
		section(w, "Asks each of your people for", people)
	}
	section(w, says(moduleasks.LineBox), now.Box)
	section(w, says(moduleasks.LineGit), hostsSaid(now.Git))
	if len(now.Servers) > 0 {
		section(w, "Gives agents the tool sets", append(slices.Clone(now.Servers), "The tools there are their maker's, who can change them. "+
			"With them an agent can make changes at "+title+", as far as what it signs in with allows."))
	}
	if now.Program {
		section(w, says(moduleasks.LineProgram), []string{"It reaches nothing but the addresses this integration sends requests to. " +
			"The engine sends each request for it, and signs in there itself."})
	}
	about := "It turns that access off, or takes it away with the agent. Where you choose what the agent may do there, " +
		"it changes that too."
	switch {
	case now.Accounts && now.AccountsChosen:
		section(w, says(moduleasks.LineChosen), []string{"The others work there with your company's account.", about})
	case now.Accounts:
		section(w, says(moduleasks.LineAccounts), []string{about})
	case now.AccountsChosen:
		section(w, says(moduleasks.LineAsCompany), []string{"An agent whose access you never chose moves to it from its own, " +
			"which is turned off and kept."})
	}
	var permissions []string
	for _, p := range now.Permissions {
		permissions = append(permissions, p.Label)
	}
	section(w, "Gives each agent the ones you choose of", permissions)
	if now.Ends {
		section(w, says(moduleasks.LineEnds), []string{"When you turn the agent off or paste another, it stops " +
			"working everywhere. Give each agent one of its own."})
	}
	for _, t := range now.Trips {
		trips = append(trips, t.Label)
	}
	section(w, says(moduleasks.LineTrips), trips)
	var runs, texts []string
	for _, r := range now.Runs {
		if r.Text {
			texts = append(texts, r.Label)
		} else {
			runs = append(runs, r.Label)
		}
	}
	if len(runs) > 0 {
		section(w, says(moduleasks.LineRuns), append(runs, "It runs with your own rights there. You see all of it first."))
	}
	if len(texts) > 0 {
		section(w, says(moduleasks.LineTexts), append(texts, "What you paste works there with your own rights. You see all of it first."))
	}
	if slices.Contains(now.Jobs, moduleasks.JobChat) {
		section(w, says(moduleasks.LineChat), []string{"You choose it as the chat with chat.backend, in place of Chatlet. " +
			"Until you do, an agent named in a message there answers there, and nothing else changes."})
	}
	if slices.Contains(now.Jobs, moduleasks.JobChatThread) {
		section(w, says(moduleasks.LineChatThread), []string{"An agent is shown what was said before in a thread it answers in. " +
			"It takes the program's word for what that was, and who said it."})
	}
	if now.Spend != nil {
		section(w, says(moduleasks.LineSpend), []string{"An administrator allows each call that does, within the two caps " +
			"you set for each account: for one change, and for a day. An account without them spends nothing."})
	}
	if slices.Contains(now.Jobs, moduleasks.JobCodeHost) {
		section(w, says(moduleasks.LineCodeHost), []string{"Once you connect it, the engine reads repositories, changes and checks through it, " +
			"as your agents there. What it says decides whether a merge or a deployment they ask for can go ahead, " +
			"and the merge is made through it."})
	}
	if slices.Contains(now.Jobs, moduleasks.JobTracker) {
		section(w, says(moduleasks.LineTracker), []string{"You choose it as the work tracker with tracker.backend, in place of " +
			"Worklet. Until you do, your agents have its tools and nothing else changes."})
	}
	if slices.Contains(now.Jobs, moduleasks.JobKnowledge) {
		section(w, says(moduleasks.LineKnowledge), []string{"You choose it as the knowledge base with knowledge.backend, in place of " +
			"Doclet. Your agents then search it, and are given the tool skills they find there: whoever can edit those pages tells " +
			"them what to do. Until you do, your agents have its tools and nothing else changes."})
	}
	section(w, "Lets agents change things with", writes)
	section(w, "Lets agents read with", reads)
	for _, c := range now.Checks {
		checks = append(checks, c.Name+": "+c.About)
	}
	section(w, "Lets Crewlet look up at "+title+", without an agent", checks)
	for _, p := range now.Atlas {
		parts = append(parts, p.Label+", as "+p.As)
	}
	if slices.Contains(now.Jobs, moduleasks.JobCodeFiles) {
		parts = append(parts, "What the deploy and dependency files of your repositories say, which the engine reads through it")
	}
	section(w, says(moduleasks.LineAtlas), parts)
	section(w, "Says which of these there are the company's own", now.Owns)
	for _, e := range now.Events {
		events = append(events, sentences(append([]string{e.Did}, e.Told...)))
	}
	section(w, "Wakes agents when one of these happens at "+title+", and tells them", events)
}

func hostsSaid(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, moduleasks.HostSaid(h))
	}
	return out
}

// answers names each answer, and whose it is where one agent gave it.
func answers(all []modulesapi.Answer) []string {
	var out []string
	for _, a := range all {
		if a.Agent != "" {
			a.Label += ", of " + a.Agent
		}
		out = append(out, a.Label)
	}
	return out
}

// errNotAgreed is a question that was not answered with a yes.
var errNotAgreed = errors.New("nothing was changed")

// agree asks before a change. No answer is a no: a script says -yes.
func agree(stdin io.Reader, stdout io.Writer, question string, yes bool) error {
	if yes {
		return nil
	}
	fmt.Fprintf(stdout, "%s [y/N] ", question)
	line, err := bufio.NewReader(stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	}
	if errors.Is(err, io.EOF) && line == "" {
		fmt.Fprintln(stdout)
		return fmt.Errorf("%w: nobody answered; pass -yes to go ahead without the question", errNotAgreed)
	}
	return errNotAgreed
}

// changeModules changes one entry of the company's modules, nil removing it,
// and takes the stale answers off in the same change.
func changeModules(ctx context.Context, client *nodeClient, name string, entry any, stale []modulesapi.Answer, summary string) error {
	header := http.Header{"X-Summary": {summary}}
	change := map[string]any{"modules": map[string]any{name: entry}}
	connections, agents := map[string]any{}, map[string][]modulesapi.Answer{}
	for _, a := range stale {
		if a.Agent != "" {
			agents[a.Agent] = append(agents[a.Agent], a)
			continue
		}
		connection, _ := connections[a.Connection].(map[string]any)
		if connection == nil {
			connection = map[string]any{}
			connections[a.Connection] = connection
		}
		if a.Setting == "" { // Its spending caps, which no setting asks for.
			connection["spend"] = nil
			continue
		}
		settings, _ := connection["settings"].(map[string]any)
		if settings == nil {
			settings = map[string]any{}
			connection["settings"] = settings
		}
		settings[a.Setting] = nil
	}
	if len(connections) > 0 {
		change["integrations"] = connections
	}
	if len(agents) > 0 {
		// A PATCH REPLACES A LIST WHOLE, so the agents go back as they were
		// read, less those answers, and only over the settings they were read
		// from.
		reading := *client
		reading.maxAnswer = maxConfigResponseBytes
		var document map[string]any
		read, err := reading.exchange(ctx, http.MethodGet, "/config", nil, nil, &document)
		if err != nil {
			return err
		}
		header.Set("If-Match", read.Get("ETag"))
		for _, list := range []string{"roles", "units"} {
			if withoutAnswers(document[list], agents) {
				change[list] = document[list]
			}
		}
	}
	patch, err := json.Marshal(change)
	if err != nil {
		return err
	}
	return client.patiently(moduleWait).send(ctx, http.MethodPatch, "/config", header, patch, nil)
}

// withoutAnswers takes each agent's answers out of a list of roles or units,
// at any depth, and says whether there was one.
func withoutAnswers(list any, agents map[string][]modulesapi.Answer) (changed bool) {
	entries, _ := list.([]any)
	for _, e := range entries {
		entry, _ := e.(map[string]any)
		handle, _ := entry["handle"].(string)
		for _, a := range agents[handle] {
			connections, _ := entry["integrations"].(map[string]any)
			connection, _ := connections[a.Connection].(map[string]any)
			settings, _ := connection["settings"].(map[string]any)
			_, there := settings[a.Setting]
			delete(settings, a.Setting)
			changed = changed || there
		}
		for _, inner := range []string{"roles", "children"} {
			changed = withoutAnswers(entry[inner], agents) || changed
		}
	}
	return changed
}

func moduleRemove(environ config.Source, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	name, args := splitSubject(args)
	if name == "" {
		return errors.New("name the module to remove, as `crewlet module list` prints it")
	}
	var yes bool
	client, err := nodeClientFor(environ, args, "module remove "+name, stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&yes, "yes", false, "remove it without asking")
	})
	if err != nil {
		return err
	}
	ctx := context.Background()
	m, err := installedAs(ctx, client, name)
	switch {
	case err != nil:
		return err
	case m == nil:
		return fmt.Errorf("this company installed no module named %s", name)
	case len(m.Connections) > 0:
		return fmt.Errorf("%s is connected as %s; disconnect it first, on the dashboard's Integrations page",
			m.Title, words.And(m.Connections))
	}
	if err := agree(stdin, stdout, fmt.Sprintf("Remove %s %s (%s)?", m.Title, m.Version, name), yes); err != nil {
		return err
	}
	if err := changeModules(ctx, client, name, nil, nil, fmt.Sprintf("Remove %s %s", m.Title, m.Version)); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s is removed.\n", m.Title)
	return nil
}

// ---- the author's half ---------------------------------------------------- //

// packed is a module's package, from its folder or a file packed before.
func packed(from string) ([]byte, *module.Definition, error) {
	info, err := os.Stat(from)
	if err != nil {
		return nil, nil, err
	}
	var archive []byte
	if info.IsDir() {
		var files pack.Files
		if files, err = pack.Folder(os.DirFS(from)); err == nil {
			archive, err = pack.Write(files)
		}
	} else {
		archive, err = os.ReadFile(from)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", from, err)
	}
	d, _, err := pack.Open(archive)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", from, err)
	}
	return archive, d, nil
}

// compiler compiles modules' programs as a node does, in a folder of this run's own that
// done removes, and never in the one a node on this machine keeps its modules' in.
func compiler() (programs *modulehost.Host, done func(), err error) {
	dir, err := os.MkdirTemp("", "crewlet-programs-")
	if err != nil {
		return nil, nil, err
	}
	programs = modulehost.New(modulehost.Config{Dir: dir})
	return programs, func() { programs.Close(); _ = os.RemoveAll(dir) }, nil
}

// runs refuses a package whose program no node would run, as a node would.
func runs(ctx context.Context, d *module.Definition, archive []byte) error {
	if d.Program == nil {
		return nil
	}
	programs, done, err := compiler()
	if err != nil {
		return err
	}
	defer done()
	return programs.Prepare(ctx, modulehost.Program{Module: d.Name, SHA256: d.Program.SHA256, Protocol: d.Program.Protocol,
		Open: func(context.Context) (io.ReadCloser, error) {
			files, err := pack.Read(archive)
			return io.NopCloser(bytes.NewReader(files.Program)), err
		}})
}

func modulePack(args []string, stdout, stderr io.Writer) error {
	dir, args := splitSubject(args)
	fs := flag.NewFlagSet("module pack", flag.ContinueOnError)
	fs.SetOutput(stderr)
	out := fs.String("o", "", "the file to write (default NAME-VERSION.tar.gz here)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, given := onePositional(fs, dir)
	if given != 1 {
		return errors.New("name the one folder that holds the module's " + pack.Definition)
	}
	archive, d, err := packed(dir)
	if err == nil {
		err = runs(context.Background(), d, archive)
	}
	if err != nil {
		return err
	}
	to := cmp.Or(*out, d.Name+"-"+d.Version+".tar.gz")
	if err := os.WriteFile(to, archive, 0o644); err != nil { //nolint:gosec // A package is published as it is.
		return err
	}
	fmt.Fprintf(stdout, "%s: %s %s, %d KB\n%s\n\nWhat it asks a company for:\n", to, d.Title, d.Version,
		(len(archive)+1023)>>10, pack.Digest(archive))
	printAllAsks(stdout, d.Title, moduleasks.Of(d))
	return nil
}

func modulePush(environ config.Source, args []string, stdout, stderr io.Writer) error {
	return pushModule(environ, args, stdout, stderr, registry.New())
}

// publisher is the registry an author publishes to.
type publisher interface {
	window
	Push(ctx context.Context, r registry.Reference, archive []byte, login registry.Login) error
}

// window is what a registry shows of what was published.
type window interface {
	Published(ctx context.Context, r registry.Reference, login registry.Login) (string, error)
}

func pushModule(environ config.Source, args []string, stdout, stderr io.Writer, to publisher) error {
	from, args := splitSubject(args)
	address, args := splitSubject(args)
	fs := flag.NewFlagSet("module push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	check := fs.Bool("check", false, "say whether this version can be published, and publish nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if from == "" || address == "" || fs.NArg() > 0 {
		return errors.New("name the module's folder or package file, then the address to publish it at, " +
			"such as ghcr.io/acme/crewlet-stripe")
	}
	archive, d, err := packed(from)
	if err == nil {
		err = runs(context.Background(), d, archive)
	}
	if err != nil {
		return err
	}
	r, err := registry.ParseReference(address)
	if err != nil {
		return err
	}
	// THE MODULE'S OWN VERSION, so an address and what is behind it can't
	// come to say two.
	if r.Version != "" && r.Version != d.Version {
		return fmt.Errorf("the address says version %s and the module %s; leave the address without one", r.Version, d.Version)
	}
	r.Version = d.Version
	user, _ := environ.Lookup(registryUserEnv)
	token, _ := environ.Lookup(registryTokenEnv)
	login := registry.Login{User: user, Token: token}
	ctx, digest := context.Background(), pack.Digest(archive)
	if *check {
		there, err := to.Published(ctx, r, login)
		switch {
		case err != nil:
			return err
		case there != "" && there != digest:
			return fmt.Errorf("%s: %w", r, registry.ErrPublished)
		case there == "":
			fmt.Fprintf(stdout, "%s isn't published yet\n%s\n", r, digest)
		default:
			fmt.Fprintf(stdout, "%s is published already\n%s\n", r, digest)
		}
		return nil
	}
	if err := to.Push(ctx, r, archive, login); err != nil {
		if token == "" {
			return fmt.Errorf("%w\n%s is not set; it and %s are how this command signs in", err, registryTokenEnv, registryUserEnv)
		}
		return err
	}
	fmt.Fprintf(stdout, "%s\n%s\n", r, digest)
	return fetchable(ctx, to, r)
}

// fetchable reads back what was just published as a node does, which has no
// sign-in: a registry may keep a new repository to its owner, who would hear of
// it from the first company that can't install the module.
func fetchable(ctx context.Context, from window, r registry.Reference) error {
	switch there, err := from.Published(ctx, r, registry.Login{}); {
	case err != nil:
		return fmt.Errorf("it is published, and reading it back as a node does failed: %w", err)
	case there == "":
		return fmt.Errorf("it is published, and %s shows it to nobody without a sign-in, so no node can fetch it: "+
			"make %s public there, then run this again", r.Host, r.Repository)
	}
	return nil
}

// uncheckedNote tells a registry that is away from an engine that refuses a module.
const uncheckedNote = "A version that could not be fetched was not checked, which says nothing of this engine: run it again."

// refusedOrder is what to do about a listed version this engine refuses. A company
// may run it today, and its nodes would refuse it once they run this engine.
const refusedOrder = `A company that runs a refused version could not run it on this engine.
If a change to the engine is why, and it is meant to be, land it in this order:
  1. publish a version of the module that the engine reads before and after the change, and list it
  2. take the refused version off the catalog
  3. merge the engine's change`

// filesAtOnce bounds how many modules' files are published at one time.
const filesAtOnce = 8

// catalogOptions are the flags of the catalog command.
type catalogOptions struct {
	dir, address string

	unsigned           bool
	since, list, allOf string
}

func (o catalogOptions) check() error {
	switch {
	case o.dir == "":
		return errors.New("name the folder with one file for each module")
	case o.unsigned && o.address != "":
		return errors.New("-unsigned writes the list and publishes nothing: leave the address out, or give it as -since")
	case o.since != "" && !o.unsigned:
		return errors.New("-since goes with -unsigned")
	case (o.list != "") != (o.address != ""):
		return errors.New("an address and -list go together: the list to sign, which -unsigned wrote, and where to publish it")
	case o.allOf != "" && !o.unsigned && o.list == "":
		return errors.New("-all-of goes with -unsigned or -list: without them a version that is gone is refused, whoever's it is")
	}
	return nil
}

// catalogRegistry is where a catalog's packages, its list and the files that it names are.
type catalogRegistry interface {
	modulecatalog.Packages
	modulecatalog.Registry
	window
	Replace(ctx context.Context, r registry.Reference, list []byte, login registry.Login) error
	ReplaceListed(ctx context.Context, r registry.Reference, details, logo []byte, login registry.Login) error
}

func moduleCatalog(environ config.Source, args []string, stdout, stderr io.Writer) error {
	return runCatalog(environ, args, stdout, stderr, registry.New())
}

// runCatalog makes the signed list of modules a catalog's folder names, in two halves that need
// not run on one machine: -unsigned opens the packages and has no key, -list has the key and
// opens none. With neither it only checks the folder.
func runCatalog(environ config.Source, args []string, stdout, stderr io.Writer, client catalogRegistry) error {
	var o catalogOptions
	o.dir, args = splitSubject(args)
	o.address, args = splitSubject(args)
	fs := flag.NewFlagSet("module catalog", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&o.unsigned, "unsigned", false, "write the list, unsigned, to the standard output")
	fs.StringVar(&o.since, "since", "", "with -unsigned: the address of the list to take over from, so that only what is new is read")
	fs.StringVar(&o.list, "list", "", "with an address: the file that -unsigned wrote, to be signed without opening a package")
	fs.StringVar(&o.allOf, "all-of", "", "refuse a list without every version of this publisher's")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%q is one too many: name one folder, then one address, and the flags after them", fs.Arg(0))
	}
	// A VARIABLE THAT NOBODY SET is no flag left out: without -all-of, a list that lacks its
	// publisher's own versions would be signed.
	var empty string
	fs.Visit(func(f *flag.Flag) {
		if f.Value.String() == "" {
			empty = f.Name
		}
	})
	if empty != "" {
		return fmt.Errorf("-%s has an empty value", empty)
	}
	if err := o.check(); err != nil {
		return err
	}
	ctx, folder := context.Background(), os.DirFS(o.dir)
	index, err := catalogList(ctx, o, folder, stderr, client)
	if err == nil && o.allOf != "" {
		err = index.Whole(folder, o.allOf)
	}
	var missing []modulecatalog.Missing
	if err == nil && o.list != "" {
		missing, err = index.Missing(folder)
	}
	if err != nil {
		return err
	}
	for _, m := range missing {
		fmt.Fprintf(stderr, "left out %s %s: it isn't in %s\n", m.Module, m.Version, o.list)
	}
	said := stdout
	if o.unsigned {
		said = stderr
	}
	for _, e := range index.Modules {
		fmt.Fprintf(said, "%s: %s, %d versions, the newest %s\n", e.Name, e.Title, len(e.Versions), e.Versions[0].Version)
	}
	switch {
	case o.unsigned:
		return printJSON(stdout, index)
	case o.address != "":
		return publishList(ctx, environ, index, o.address, stdout, client)
	}
	return nil
}

// catalogList is the list that o asks for: one that is written already, or one made now.
func catalogList(ctx context.Context, o catalogOptions, folder fs.FS, stderr io.Writer, client catalogRegistry) (*modulecatalog.Index, error) {
	if o.list != "" {
		file, err := os.ReadFile(o.list)
		if err != nil {
			return nil, err
		}
		return modulecatalog.Unsigned(file, folder, time.Now())
	}
	programs, done, err := compiler()
	if err != nil {
		return nil, err
	}
	defer done()
	made := modulecatalog.Options{LeaveOut: o.unsigned}
	if o.unsigned {
		made.Log = func(line string) { fmt.Fprintln(stderr, line) }
	}
	if o.since != "" {
		keys, keysErr := modulecatalog.Keys()
		if keysErr != nil {
			return nil, keysErr
		}
		if made.Last, err = published(ctx, o.since, keys, client, made.Log); err != nil {
			fmt.Fprintf(stderr, "every version is read, since none can be taken over: %v\n", err)
		}
	}
	index, err := modulecatalog.Build(ctx, folder, client, programs, time.Now(), made)
	if unfetched := (*modulecatalog.Unfetched)(nil); errors.As(err, &unfetched) {
		err = fmt.Errorf("%w\n\n%s", err, uncheckedNote)
	}
	if refused := (*modulecatalog.Refusal)(nil); errors.As(err, &refused) {
		err = fmt.Errorf("%w\n\n%s", err, refusedOrder)
	}
	return index, err
}

// published is the catalog at address, where one of keys signed its list.
func published(ctx context.Context, address string, keys []ed25519.PublicKey, client catalogRegistry, log func(string)) (*modulecatalog.Index, error) {
	reader, err := modulecatalog.NewReader(address, keys, client)
	if err != nil {
		return nil, err
	}
	return reader.Index(ctx, log)
}

// publishList signs the list and publishes it at address, in place of the one there, with
// the files it names beside it: each module's under its own name.
func publishList(ctx context.Context, environ config.Source, index *modulecatalog.Index, address string, stdout io.Writer, client catalogRegistry) error {
	r, err := registry.ParseReference(address)
	if err != nil {
		return err
	}
	r.Version = cmp.Or(r.Version, modulecatalog.Tag)
	if slices.ContainsFunc(index.Modules, func(e modulecatalog.Entry) bool { return e.Name == r.Version }) {
		return fmt.Errorf("the list can't be published at %s: a module is named %s, and its files go there", r, r.Version)
	}
	written, _ := environ.Lookup(catalogKeyEnv)
	if written == "" {
		return fmt.Errorf("%s is not set; it holds the catalog's private key, as openssl genpkey -algorithm ed25519 writes it", catalogKeyEnv)
	}
	key, err := modulecatalog.ParseSigningKey([]byte(written))
	if err != nil {
		return fmt.Errorf("%s: %w", catalogKeyEnv, err)
	}
	sealed, err := modulecatalog.Seal(index, key)
	if err != nil {
		return err
	}
	user, _ := environ.Lookup(registryUserEnv)
	token, _ := environ.Lookup(registryTokenEnv)
	login := registry.Login{User: user, Token: token}
	publishing, all := errgroup.WithContext(ctx)
	publishing.SetLimit(filesAtOnce)
	for _, m := range sealed.Files {
		publishing.Go(func() error {
			return client.ReplaceListed(all, registry.Reference{Host: r.Host, Repository: r.Repository, Version: m.Name}, m.Details, m.Logo, login)
		})
	}
	// THE LIST LAST, and only after all it names: a node may read it at once.
	if err := publishing.Wait(); err != nil {
		return err
	}
	if err := client.Replace(ctx, r, sealed.List, login); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s lists %d modules\n", r, len(index.Modules))
	return fetchable(ctx, client, r)
}

// sentences are said in one line, each with the full stop that its author may have left out.
func sentences(said []string) string {
	var b strings.Builder
	for _, s := range said {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s)
		if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "!") {
			b.WriteByte('.')
		}
	}
	return b.String()
}
