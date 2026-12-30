package main

import (
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/words"
)

// fleetFiles is where the company's files are, and how far they have come to where the whole fleet is told to keep them: ONE THING, which
// several of its settings say together ([config.OfFiles]).
type fleetFiles struct {
	In      string   `json:"in"`
	Also    []string `json:"also"`
	Next    string   `json:"next"`
	GivenUp []string `json:"given_up"`
	Count   *struct {
		Files int   `json:"files"`
		Bytes int64 `json:"bytes"`
	} `json:"count"`
	Met   bool   `json:"met"`
	Waits string `json:"waits"`
	Pass  *struct {
		Held    filesDone  `json:"held"`
		Copied  filesDone  `json:"copied"`
		Damaged filesFound `json:"damaged"`
		Failed  filesFound `json:"failed"`
		Lost    filesFound `json:"lost"`
	} `json:"pass"`
	Emptying *struct {
		Bytes int64     `json:"bytes"`
		From  time.Time `json:"from"`
		Waits string    `json:"waits"`
	} `json:"emptying"`
}

type filesDone struct {
	Files int `json:"files"`
}

type filesFound struct {
	Count int      `json:"count"`
	First []string `json:"first"`
}

// on is how far they are on their way, a sentence without its full stop. BY TENTHS of the older ones, so that whoever follows it reads another
// line now and then, and not one for each file. A walk through them begins anew once no node puts anything elsewhere, so this says how far that
// is and never how many have come.
func (f *fleetFiles) on() string {
	if f == nil {
		return "Nobody says where the company's files are"
	}
	in := backendName(f.In)
	says := "The company's files are in " + in
	switch {
	case f.Next != "":
		says = fmt.Sprintf("The company's files stay in %s until every node that runs can use %s", in, backendName(f.Next))
	case len(f.Also) > 0 && f.Pass != nil && f.Count != nil && f.Count.Files > 0:
		through := min(f.Pass.Held.Files+f.Pass.Copied.Files+f.Pass.Damaged.Count+f.Pass.Failed.Count, f.Count.Files)
		says = fmt.Sprintf("New files go into %s, and the older ones are copied there: the engine is through about %d %% of them", in,
			10*through/f.Count.Files*10)
	case len(f.Also) > 0:
		says = fmt.Sprintf("New files go into %s, and the older ones are copied there", in)
	}
	if f.Waits != "" {
		says += ". It waits: " + f.Waits
	}
	return says
}

// said is where they are, which stores they go on without, what they left behind in the fleet's own, and what the last walk through them found
// missing, in lines, "" where nobody knows.
func (f *fleetFiles) said() string {
	if f == nil || f.In == "" {
		return ""
	}
	out := f.on()
	if f.Met && f.Count != nil {
		out += fmt.Sprintf(": %s, %s", words.Count(f.Count.Files, "file", "files"), objstore.SizeAbout(f.Count.Bytes))
	}
	out += ".\n"
	for _, store := range f.GivenUp {
		out += "They go on without what " + backendName(store) + " doesn't give back, which somebody gave up.\n"
	}
	if e := f.Emptying; e != nil {
		out += fmt.Sprintf("What they left in %s, %s, ", backendName(string(config.ObjectBackendNATS)), objstore.SizeAbout(e.Bytes))
		if e.Waits != "" {
			out += "stays there for now: " + e.Waits + ".\n"
		} else {
			out += "is deleted after " + e.From.Local().Format(time.DateTime) + ".\n"
		}
	}
	if f.Pass == nil || f.Pass.Lost.Count == 0 {
		return out
	}
	lost := f.Pass.Lost
	out += fmt.Sprintf("No store had %s any more that the company's records name:\n", words.Count(lost.Count, "file", "files"))
	for _, name := range lost.First {
		out += "  " + name + "\n"
	}
	if more := lost.Count - len(lost.First); more > 0 {
		out += fmt.Sprintf("  and %d more\n", more)
	}
	return out
}
