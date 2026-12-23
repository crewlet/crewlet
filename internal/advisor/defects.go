package advisor

// ClassEngineDefect is the owner's: a bug of Crewlet's own that the engine found in itself
// and the project has not been told of (internal/issuereport, ADR-0101).
const ClassEngineDefect Class = "engine.defect"

// privateReport is where a bug that somebody outside may be able to use goes, and never an
// issue: the project's private report on GitHub (SECURITY.md).
const privateReport = "https://github.com/crewlet/crewlet/security/advisories/new"

// engineDefect is one finding per defect, whichever nodes met it. No setting fixes one, so
// its fix is to tell the project, out of the engine's own record of it: that holds nothing
// of the company's, and its page drafts the issue from it.
func engineDefect(ev Evidence, _ func(string) SeatKind) []Finding {
	var out []Finding
	for _, d := range ev.Defects {
		fix := Fix{Kind: FixDraftIssue, Options: []Option{}, Target: d.Fingerprint,
			Sentence:  "Read the draft issue on this finding's page, and file it on GitHub.",
			Unchanged: "Crewlet files nothing by itself unless bug reports are on, in Settings › Diagnostics."}
		if d.Held {
			fix = Fix{Kind: FixExternalStep, Options: []Option{}, Target: d.Fingerprint, URL: privateReport,
				Sentence: "Copy the report on this finding's page into a private report to the Crewlet team, " +
					"never a public issue: somebody outside your company may be able to cause this crash.",
				Unchanged: "Crewlet never sends this one by itself, whatever Settings › Diagnostics says."}
		}
		f := stallFinding(ClassEngineDefect, AreaSetup, Subject{Kind: SubjectCompany}, d.Title,
			[]Fact{{Key: "first_met_hours", Value: hoursBefore(ev.Until, d.FirstAt)}}, nil, fix)
		f.Focus = d.Fingerprint
		out = append(out, f)
	}
	return out
}
