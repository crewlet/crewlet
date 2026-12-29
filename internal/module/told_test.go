package module

import (
	"strings"
	"testing"
)

// translator is a small module of tools alone, as somebody's first one is.
const translator = `format: 1
name: translator
version: 0.1.0
title: Translator
summary: Agents translate texts.
category: other
hosts: ["{company.plan.host}.example.com"]
company:
  settings:
    plan:
      kind: choice
      label: Plan
      options:
        - {value: free, label: Free, with: {host: api-free}}
        - {value: pro, label: Pro, with: {host: api}}
    api_key: {kind: secret, label: API key}
  check:
    get: https://{company.plan.host}.example.com/v2/usage
auth:
  company:
    headers: {Authorization: "Key {company.api_key}"}
tools:
  translate:
    about: Translate texts.
    args:
      texts: {kind: list, about: The texts}
      to: {about: The language}
    post: https://{company.plan.host}.example.com/v2/translate
    as: company
    json: {text: "{args.texts}", target: "{args.to}"}
  languages:
    about: List the languages.
    get: https://{company.plan.host}.example.com/v3/languages
    as: company
    answer: {codes: "[].lang"}
`

// TestAFirstMistakeIsToldAtItsPlaceAndOnce holds the mistakes that people made in their
// first module to one problem each: the line it is on, what is wrong, and what to write.
func TestAFirstMistakeIsToldAtItsPlaceAndOnce(t *testing.T) {
	if _, err := Parse([]byte(translator)); err != nil {
		t.Fatalf("the module itself: %v", err)
	}
	host := "\n    get: https://{company.plan.host}.example.com/v3/languages\n"
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"a host without its quotes": {[]string{`["{company.plan.host}.example.com"]`, `[{company.plan.host}.example.com]`},
			"line 7: is no YAML: did not find expected ',' or ']'. What holds {company.plan.host} goes in quotes, all of it"},
		"a path without its quotes": {[]string{`{codes: "[].lang"}`, `{codes: [].lang}`},
			"line 35: is no YAML: did not find expected ',' or '}'. A value that begins with a bracket or a brace goes in quotes, and so does one with a comma in it"},
		"a quote that is not closed": {[]string{`{kind: secret, label: API key}`, `{kind: secret, label: "API key}`},
			`line 16: is no YAML: did not find expected ',' or '}'. A value that begins with a bracket or a brace goes in quotes, and so does one with a comma in it`},
		"a tab": {[]string{"    about: List", "\tabout: List"},
			"line 32: is no YAML: found character that cannot start any token. It is indented with a tab: write spaces"},
		"a colon in a text": {[]string{"List the languages.", "List: the languages."},
			"line 32: is no YAML: mapping values are not allowed in this context. A text that holds a colon and a space goes in quotes"},

		"an argument without its quotes": {[]string{`{text: "{args.texts}"`, `{text: {args.texts}`},
			`line 30: tools.translate.json.text is an object to YAML, with a key called args.texts: write "{args.texts}", in quotes, for what stands at that place`},
		"one in a list without them": {[]string{`{text: "{args.texts}", target: "{args.to}"}`, `{text: "{args.texts}", target: [{args.to}]}`},
			`line 30: tools.translate.json.target[0] is an object to YAML, with a key called args.to: write "{args.to}", in quotes, for what stands at that place`},
		"an argument in two braces": {[]string{`target: "{args.to}"`, `target: "{{args.to}}"`},
			"line 30: tools.translate.json.target has {{args.to}}, which would be sent as it is written: a place has one brace on each side"},
		"an argument nobody sends": {[]string{`, target: "{args.to}"`, ""},
			"line 27: tools.translate.args.to is asked for, and the request does not use it"},
		"an argument by its name alone": {[]string{`target: "{args.to}"`, `target: "{to}-{args.to}"`},
			"line 30: tools.translate.json.target names {to}, which nothing here fills: an argument is written {args.to}"},
		"a setting by its name alone": {[]string{"v3/languages", "v3/{plan}/languages"},
			"line 33: tools.languages.get names {plan}, which nothing here fills: write {company.plan}"},
		"a place misspelt": {[]string{"v3/languages", "v3/{company.plna}/languages"},
			`line 33: tools.languages.get names {company.plna}, which nothing here fills. What it may name is "company.plan" and "company.plan.host"`},
		"a path as JSONPath writes it": {[]string{`"[].lang"`, "$.lang"},
			"line 35: tools.languages.answer.codes is no path into the message: it begins with $, and a path begins with its first key: write lang"},

		"an option without its host": {[]string{"label: Free, with: {host: api-free}", "label: Free"},
			`line 11: company.settings.plan has no host under with for "free", and the other options do: {company.plan.host} needs one of each`},
		"a kind of setting there is not": {[]string{"kind: choice", "kind: select"}, `line 11: company.settings.plan.kind is "select": choose`},

		"a host as an address": {[]string{`["{company.plan.host}.example.com"]`, `["https://api.example.com"]`},
			`line 7: hosts[0] must be a host alone, such as api.example.com or "{company.region}.example.com", or one url setting: leave out https://`},
		"a host with a path": {[]string{`["{company.plan.host}.example.com"]`, `["api.example.com/v2"]`},
			`line 7: hosts[0] must be a host alone, such as api.example.com or "{company.region}.example.com", or one url setting: leave out all but the name`},
		"a wildcard": {[]string{`["{company.plan.host}.example.com"]`, `["*.example.com"]`},
			`line 7: hosts[0] must be a host alone, such as api.example.com or "{company.region}.example.com", or one url setting: there is no wildcard, so list each host`},
		"no hosts": {[]string{`hosts: ["{company.plan.host}.example.com"]` + "\n", ""},
			`line 1: needs "hosts", the list of where requests go: "{company.plan.host}.example.com"`},
		"a host that is not listed": {[]string{host, "\n    get: https://api.example.net/v3/languages\n"},
			"line 33: tools.languages goes to api.example.net, which hosts does not list: add it there if it is the vendor's"},
		"nobody to sign as": {[]string{host + "    as: company\n", host},
			`line 32: tools.languages goes out as "agent", and auth has none by that name: write as with "company" or "nobody"`},
		"a name with a dash": {[]string{"name: translator", "name: translator-x"},
			"line 2: name must be small letters, digits and single underscores, beginning with a letter"},
	} {
		t.Run(name, func(t *testing.T) {
			file := translator
			for i := 0; i < len(c.replace); i += 2 {
				if strings.Count(file, c.replace[i]) != 1 {
					t.Fatalf("the file has %q %d times", c.replace[i], strings.Count(file, c.replace[i]))
				}
				file = strings.Replace(file, c.replace[i], c.replace[i+1], 1)
			}
			_, err := Parse([]byte(file))
			if err == nil || !strings.HasPrefix(err.Error(), c.want) || strings.Contains(err.Error(), "\n") {
				t.Errorf("want this alone:\n%s\ngot:\n%v", c.want, err)
			}
		})
	}
}

// TestAKeyThatIsMeantWithADotIsSent keeps the way out: a body whose key has a dot and
// whose value is nothing says its null.
func TestAKeyThatIsMeantWithADotIsSent(t *testing.T) {
	file := strings.Replace(translator, `target: "{args.to}"`, `target: "{args.to}", more: {user.name: null}`, 1)
	d, err := Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := d.Tool("translate")
	body, err := tool.Request.JSON.Fill(func(string) (any, bool, error) { return "x", true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if more, _ := body.(map[string]any)["more"].(map[string]any); len(more) != 1 {
		t.Errorf("the body is %v", body)
	}
}
