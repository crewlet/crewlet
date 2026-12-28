package skills_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/agent/skills"
)

// A WIKI MAKES A LINE OF ITS OWN OF A `---`, so a skill's head may stand in a code block
// there, whatever the fence and with its own dashes or without. A page that begins with
// anything else is as it was, and is no skill.
//
// Mutations: read the head only where it stands bare; end the block at a shorter fence.
func TestASkillIsReadFromAWikisPageWhereItsHeadIsACodeBlock(t *testing.T) {
	t.Parallel()
	const head = "key: deploy\ntitle: Deploying\nsummary: how this company deploys\ntrigger:\n  tool: deploy"
	for name, page := range map[string]string{
		"bare":                 "---\n" + head + "\n---\nTag the release.\n",
		"in a block":           "```\n" + head + "\n```\nTag the release.\n",
		"in a named block":     "\n```yaml\n" + head + "\n```\nTag the release.\n",
		"with its own dashes":  "~~~yaml\n---\n" + head + "\n---\n~~~\nTag the release.\n",
		"in a longer fence":    "````yaml\n" + head + "\n````\nTag the release.\n",
		"of a wiki on Windows": "```yaml\r\n" + "key: deploy\r\ntitle: Deploying\r\nsummary: how this company deploys\r\ntrigger:\r\n  tool: deploy" + "\r\n```\r\nTag the release.\r\n",
	} {
		skill, verdict := skills.AdmitPage(skills.Page{ID: "7", Title: "Deploying", Version: "12", Text: skills.FromMarkdown(page)},
			skills.Origin{Backend: "acme_shelf", Container: "TS"})
		if verdict != skills.PageAdmitted || skill.Key != "deploy" || skill.Body != "Tag the release." || skill.SourcePageVersion != "12" {
			t.Errorf("%s: %v, %+v", name, verdict, skill)
		}
	}
	for name, page := range map[string]string{
		"empty":                          "",
		"words":                          "Welcome to the skills.",
		"a script first":                 "```sh\nmake deploy\n```\nThat is all.",
		"a block that ends nowhere":      "```yaml\n" + head,
		"two marks, which are no fence":  "``\n" + head + "\n``\nTag the release.\n",
		"a head that is not first":       "Read this.\n```yaml\n" + head + "\n```\n",
		"closed by a shorter fence only": "````yaml\n" + head + "\n```\nTag the release.\n",
	} {
		if _, verdict := skills.AdmitPage(skills.Page{ID: "8", Text: skills.FromMarkdown(page)}, skills.Origin{}); verdict != skills.PageOrdinary {
			t.Errorf("%s: %v", name, verdict)
		}
	}
	if _, verdict := skills.AdmitPage(skills.Page{ID: "9", Title: "A book", TooLong: true}, skills.Origin{}); verdict != skills.PageUndecodable {
		t.Errorf("a page nobody was handed the text of: %v", verdict)
	}
}
