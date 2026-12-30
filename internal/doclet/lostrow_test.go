package doclet_test

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/statelog/statelogtest"
)

// lostRows is what each record of a page or a space does where something before it was lost.
func lostRows() []statelogtest.Lost {
	const create, patch = "title/create", "page/patch"
	page := []string{create}
	return append([]statelogtest.Lost{
		{Record: create, Without: []string{create}, Answer: statelogtest.Applies, Why: "a page whose parent is missing is " +
			"filed at the top, as one whose parent was purged is"},
		{Record: "title/rename", Without: page, Answer: statelogtest.LeftOut},
		{Record: "title/rename", Without: []string{patch}, Answer: statelogtest.Applies,
			Why: "the page as it was differs, and the title is the record's"},
		{Record: patch, Without: page, Answer: statelogtest.LeftOut},
		{Record: patch, Without: []string{patch}, Answer: statelogtest.Applies, Why: "the page as it was is one version older, " +
			"and what this one changes stands"},
		{Record: "page/retitle", Without: page, Answer: statelogtest.LeftOut},
		{Record: "page/retitle", Without: []string{"title/rename", patch}, Answer: statelogtest.Applies,
			Why: "it writes only while the page still has the title that it was decided against"},
		{Record: "page/tombstone", Without: page, Answer: statelogtest.LeftOut},
		{Record: "page/restore", Without: page, Answer: statelogtest.LeftOut},
		{Record: "page/tombstone", Without: []string{patch, "title/rename", "page/retitle"}, Answer: statelogtest.Applies,
			Why: "the page as it was differs, and the status is the record's"},
		{Record: "page/restore", Without: []string{patch, "title/rename", "page/retitle", "page/tombstone"},
			Answer: statelogtest.Applies, Why: "the page as it was differs, and the status is the record's"},
		{Record: "page/purge", Without: []string{create}, Answer: statelogtest.Applies,
			Why: "the marker is written all the same, and it keeps the page out"},
		{Record: "container/patch", Without: []string{"container/patch"}, Answer: statelogtest.Applies,
			Why: "the document is whole, and the space was made when this one says"},
		{Record: "container/purge", Without: []string{"container/patch", create}, Answer: statelogtest.Applies,
			Why: "it removes the space where no page is in it"},
	}, statelogtest.LostFramework()...)
}

// lostHistory is a record of every operation this log has, each about what the ones before it made.
func lostHistory() ([][]byte, error) {
	const space, empty = "SPACE", "EMPTY"
	var records []doclet.MutationRecord
	var failed error
	about := func(at doclet.Subject, op doclet.OpKind, payload any) {
		body, err := marshal(payload)
		if err != nil && failed == nil {
			failed = err
		}
		records = append(records, doclet.MutationRecord{RecordEnvelope: doclet.RecordEnvelope{
			OpID: fmt.Sprintf("op-lost-%d", len(records)), Subject: at, Op: op, Gen: 1, Writer: "suite-node",
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Scope: doclet.ScopeSet{Subject: true, Container: space}},
			Mutation: body, Actor: "suite", ActorKind: doclet.AuthorOperator})
	}
	create := func(id, title, parent string) {
		about(doclet.TitleSubject(space, title), doclet.OpCreate, doclet.CreatePayload{V: doclet.DocumentVersion, PageID: id,
			Container: space, Title: title, ParentID: parent, Body: "# " + title + "\n", Status: doclet.StatusPublished,
			Author: "suite"})
	}
	status := doclet.StatusPayload{V: doclet.DocumentVersion}
	for _, key := range []string{space, empty} {
		about(doclet.Subject{Kind: doclet.KindContainer, ID: key}, doclet.OpPatch,
			doclet.ContainerPayload{V: doclet.DocumentVersion, Key: key, Name: "The space"})
	}
	about(doclet.Subject{Kind: doclet.KindContainer, ID: space}, doclet.OpPatch,
		doclet.ContainerPayload{V: doclet.DocumentVersion, Key: space, Name: "The space", Purpose: "words"})
	create("page-1", "Plan", "")
	create("page-2", "Child", "page-1")
	create("page-3", "Draft", "")
	body, again := "# Plan\n\nfirst\n", "# Plan\n\nsecond\n"
	about(doclet.PageSubject("page-1"), doclet.OpPatch, doclet.PagePatch{V: doclet.DocumentVersion, Body: &body})
	about(doclet.PageSubject("page-1"), doclet.OpPatch, doclet.PagePatch{V: doclet.DocumentVersion, Body: &again})
	about(doclet.TitleSubject(space, "Road map"), doclet.OpRename, doclet.RenamePayload{V: doclet.DocumentVersion,
		PageID: "page-1", Container: space, Title: "Road map", FormerContainer: space, FormerTitle: "Plan"})
	about(doclet.PageSubject("page-1"), doclet.OpRetitle, doclet.RetitlePayload{V: doclet.DocumentVersion, PageID: "page-1",
		Title: "Road Map", FormerTitle: "Road map"})
	about(doclet.PageSubject("page-1"), doclet.OpTombstone, status)
	about(doclet.PageSubject("page-1"), doclet.OpRestore, status)
	about(doclet.PageSubject("page-3"), doclet.OpPurge, status)
	about(doclet.Subject{Kind: doclet.KindContainer, ID: empty}, doclet.OpPurge, status)
	if failed != nil {
		return nil, failed
	}
	return statelogtest.EncodedHistory(records, doclet.Encode, encodeSuiteRecord, doclet.KindEviction,
		doclet.KindGeneration, doclet.KindBarrier, doclet.KindTrimmed)
}
