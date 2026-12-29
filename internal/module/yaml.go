package module

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// yamlLine is where the YAML library says an error is.
var yamlLine = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^line ([0-9]+): `) })

// parserSays are how the library's parser begins what it refuses. IT NAMES THE LINE BEFORE
// the one it means, and none for the first, while its scanner names the line itself.
var parserSays = []string{"did not find expected ',' or", "did not find expected key", "did not find expected node content",
	"did not find expected '-' indicator", "did not find expected <document start>"}

// lonePlace is a place where YAML would read a mapping, and so one without quotes.
var lonePlace = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\s\[,:])(\{[a-z_]+(?:\.[a-z0-9_]+)+\})`)
})

// noYAML is what is wrong with a file that the library can't read as YAML: the line it
// stands on, and what to do where a module's file has an ordinary way to end up there.
func noYAML(file []byte, err error) Problem {
	said, line := strings.TrimPrefix(err.Error(), "yaml: "), 0
	if m := yamlLine().FindStringSubmatch(said); m != nil {
		line, _ = strconv.Atoi(m[1])
		said = said[len(m[0]):]
	}
	parser := false
	for _, begins := range parserSays {
		parser = parser || strings.HasPrefix(said, begins)
	}
	if parser {
		line++
	}
	// What is never closed is found missing at the end, which is past the last line.
	lines := strings.Split(strings.TrimRight(string(file), "\n"), "\n")
	line = min(line, len(lines))
	var text string
	if line > 0 {
		text = lines[line-1]
	}
	return Problem{Line: line, Message: "is no YAML: " + said + remedy(said, text, parser)}
}

// remedy is what to do about a line that is no YAML, and empty where nothing is likely.
func remedy(said, line string, parser bool) string {
	indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	place := lonePlace().FindStringSubmatch(line)
	switch {
	case strings.Contains(indent, "\t"):
		return ". It is indented with a tab: write spaces"
	case strings.HasPrefix(said, "mapping values are not allowed"):
		return ". A text that holds a colon and a space goes in quotes"
	case place != nil:
		return ". What holds " + place[1] + " goes in quotes, all of it"
	case strings.HasPrefix(said, "did not find expected ',' or"):
		return ". A value that begins with a bracket or a brace goes in quotes, and so does one with a comma in it"
	case parser:
		return ". Look for a quote that is not closed, or for a line indented unlike the others"
	}
	return ""
}
