package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/knowledgeapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet knowledge`: a folder of Markdown as pages of the app that is the company's
// knowledge base, and what the nodes read there as tool skills.
//
// The files and their order are this command's. The app, the credentials and the module that
// knows it are a running node's, which does one step a request (internal/api/knowledgeapi).

const knowledgeUsage = `crewlet knowledge: the app that the company's pages are in

Usage:
  crewlet knowledge import FOLDER   Publish a folder of Markdown there: knowledge
                                    pages, and the company's tool skills
  crewlet knowledge resync          Say which tool skills a node reads there now

Flags:
  -config PATH   Tier A config of the node to ask (default ./crewlet.yaml)
  -api URL       The node's API, where this machine holds no config of it
  -prune         import: delete the tool skills that an earlier import wrote and
                 no file is any more
  -dry-run       import: say what it would do, and write nothing

Each file goes to the space that its folder is named by, such as docs/ENG/, and
a tool skill to knowledge.skills_container. The node's token comes from
` + apiTokenEnv + `. In Doclet your own assistant publishes a folder.
`

func runKnowledge(environ config.Source, args []string, stdout, stderr io.Writer) error {
	sub, rest := splitSubject(args)
	switch sub {
	case "import":
		return knowledgeImport(environ, rest, stdout, stderr)
	case "resync":
		return knowledgeResync(environ, rest, stdout, stderr)
	case "", "help":
		fmt.Fprint(stderr, knowledgeUsage)
		return flag.ErrHelp
	default:
		fmt.Fprint(stderr, knowledgeUsage)
		return fmt.Errorf("unknown knowledge command %q", sub)
	}
}

// knowledgeWait is how long a node may take over one step. The longest reads a space of tool
// skills whole: a list, and a question for every twenty pages, each of them a minute at most.
const knowledgeWait = 10 * time.Minute

func knowledgeImport(environ config.Source, args []string, stdout, stderr io.Writer) error {
	folder, args := splitSubject(args)
	var prune, dryRun bool
	client, err := nodeClientFor(environ, args, "knowledge import FOLDER", stderr, func(fs *flag.FlagSet) {
		fs.BoolVar(&prune, "prune", false, "delete the tool skills that an earlier import wrote and no file is any more")
		fs.BoolVar(&dryRun, "dry-run", false, "say what it would do, and write nothing")
	})
	if err != nil {
		return err
	}
	if folder == "" {
		return errors.New("name the folder first: crewlet knowledge import docs/")
	}
	ctx := context.Background()
	client = client.patiently(knowledgeWait)
	var base knowledgeapi.Base
	if err = client.get(ctx, "/knowledge/base", &base); err != nil {
		return err
	}
	if base.Closed != "" {
		return errors.New(base.Closed)
	}
	files, err := publish.Read(folder, base.SkillsContainer)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		// AND NOTHING IS PRUNED: a path that somebody mistyped would delete every skill.
		fmt.Fprintf(stdout, "There is no Markdown file under %s, so nothing was changed.\n", folder)
		return nil
	}
	if err = allSpacesThere(ctx, client, base, publish.Spaces(files)); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s for %s:\n", words.Count(len(files), "page", "pages"), base.Title)
	for _, f := range files {
		kind := "page"
		if f.Skill != "" {
			kind = "skill"
		}
		fmt.Fprintf(stdout, "  %-5s  %-10s  %s\n", kind, f.Page.Space, f.Page.Title)
	}
	var report publish.Report
	if !dryRun {
		report, err = publish.Publish(ctx, files, func(ctx context.Context, page publish.Page) (done publish.Outcome, problem string, err error) {
			err = client.sendKeyed(ctx, http.MethodPut, "/knowledge/pages", "", page, &done)
			if problem = undone(err); problem != "" {
				err = nil
			}
			return done, problem, err
		})
	}
	printReport(stdout, report)
	if err != nil {
		return err
	}
	if prune {
		if err := pruneSkills(ctx, client, base, files, dryRun, stdout); err != nil {
			return err
		}
	}
	if dryRun {
		fmt.Fprintln(stdout, "\n-dry-run: nothing was written or deleted.")
	}
	if n := len(report.Failed); n > 0 {
		return fmt.Errorf("%s could not be written", words.Count(n, "page", "pages"))
	}
	return nil
}

// undone is why the app did not do a step, in its own words, and empty for any other error:
// that one would stand in the way of every page.
func undone(err error) string {
	if no, ok := errors.AsType[*nodeRefusal](err); ok && no.Code == string(httpjson.CodeKnowledgeFailed) {
		return no.words.Detail
	}
	return ""
}

// allSpacesThere refuses a folder that names a space the app doesn't have, before a page of
// it is written: otherwise a mistyped name is found half way.
func allSpacesThere(ctx context.Context, client *nodeClient, base knowledgeapi.Base, spaces []string) error {
	var lacking []string
	for some := range slices.Chunk(spaces, 100) {
		var answer knowledgeapi.Spaces
		if err := client.get(ctx, "/knowledge/spaces?"+url.Values{"key": some}.Encode(), &answer); err != nil {
			return err
		}
		lacking = append(lacking, answer.Lacking...)
	}
	if len(lacking) == 0 {
		return nil
	}
	return fmt.Errorf("%s has no space %s, or doesn't show it to the company's account, so nothing was published: "+
		"make it there, or name the folder by the key of a space it has", base.Title, strings.Join(lacking, ", "))
}

// pruneSkills deletes the tool skills that no file is any more, each by a request of its own.
func pruneSkills(ctx context.Context, client *nodeClient, base knowledgeapi.Base, files []publish.File, dryRun bool, stdout io.Writer) error {
	if base.SkillsContainer == "" {
		fmt.Fprintln(stdout, "\n-prune did nothing: this company has its tool skills turned off.")
		return nil
	}
	var there knowledgeapi.Imported
	if err := client.get(ctx, "/knowledge/skills/imported", &there); err != nil {
		return fmt.Errorf("nothing was deleted, since the tool skills that are there could not be read: %w", err)
	}
	gone, notes := publish.Orphans(files, there.Skills)
	verb := "Deleted"
	if dryRun {
		verb = "Would delete"
	}
	var deleted []string
	for _, skill := range gone {
		name := base.SkillsContainer + "/" + skill.Title
		if !dryRun {
			if err := client.do(ctx, http.MethodDelete, "/knowledge/skills/"+url.PathEscape(skill.ID), nil); err != nil {
				problem := undone(err)
				if problem == "" {
					return err
				}
				notes = append(notes, name+" has no file any more and could not be deleted, so every agent still has it: "+problem)
				continue
			}
		}
		deleted = append(deleted, name)
	}
	printPages(stdout, verb+" "+words.Count(len(deleted), "tool skill", "tool skills"), deleted)
	printNotes(stdout, notes)
	return nil
}

func printReport(w io.Writer, report publish.Report) {
	printPages(w, "Created "+words.Count(len(report.Created), "page", "pages"), report.Created)
	printPages(w, "Updated "+words.Count(len(report.Updated), "page", "pages"), report.Updated)
	printPages(w, words.Count(len(report.Failed), "page", "pages")+" FAILED", report.Failed)
	printNotes(w, report.Notes)
}

func printPages(w io.Writer, what string, pages []string) {
	if len(pages) > 0 {
		fmt.Fprintf(w, "\n%s:\n  %s\n", what, strings.Join(pages, "\n  "))
	}
}

// knowledgeResync has a node walk the space of the tool skills as it does by itself, and says
// what it found. IT CHANGES NOTHING: a skill that doesn't load is seen nowhere else, since
// all that is missing is guidance that no agent is given.
func knowledgeResync(environ config.Source, args []string, stdout, stderr io.Writer) error {
	client, err := nodeClientFor(environ, args, "knowledge resync", stderr, nil)
	if err != nil {
		return err
	}
	var found knowledgeapi.Skills
	if err := client.patiently(knowledgeWait).get(context.Background(), "/knowledge/skills", &found); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s has %s: %s, and %s without one.\n", found.Container, words.Count(found.Pages, "page", "pages"),
		words.Count(len(found.Loaded), "tool skill", "tool skills"), words.Count(found.Ordinary, "page", "pages"))
	for _, skill := range found.Loaded {
		fmt.Fprintf(stdout, "  %-28s %s\n", skill.Key, skill.Title)
	}
	if len(found.Undecodable) == 0 {
		return nil
	}
	printPages(stdout, words.Count(len(found.Undecodable), "page", "pages")+" that can't be read as the tool skill it says it is", found.Undecodable)
	return fmt.Errorf("%s could not be read", words.Count(len(found.Undecodable), "tool skill", "tool skills"))
}

func printNotes(w io.Writer, notes []string) {
	if len(notes) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%d note(s):\n", len(notes))
	for _, note := range notes {
		fmt.Fprintf(w, "  - %s\n", note)
	}
}
