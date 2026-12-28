package module

import (
	"slices"
	"strings"
	"testing"
)

// AN ANSWER IN XML IS READ BY THE PATHS THAT READ ONE IN JSON, a single item of a list too.
func TestAnAnswerInXMLIsReadByItsPaths(t *testing.T) {
	t.Parallel()
	const one = `<?xml version="1.0" encoding="UTF-8"?>
<AssumeRoleResponse xmlns="https://tokens.example/doc/">
  <AssumeRoleResult><Credentials><Id>A&amp;1</Id><Secret><![CDATA[s<3]]></Secret><Until/></Credentials></AssumeRoleResult>
  <x:Roles xmlns:x="urn:x"><member><Name>reader</Name></member></x:Roles>
  <Tags><member>  a b </member><member>
  </member><member>c</member></Tags>
</AssumeRoleResponse>`
	doc := Doc{Body: DecodeAnswer(one)}
	for path, want := range map[string][]string{
		"AssumeRoleResponse.AssumeRoleResult.Credentials.Id":     {"A&1"},
		"AssumeRoleResponse.AssumeRoleResult.Credentials.Secret": {"s<3"},
		"AssumeRoleResponse.AssumeRoleResult.Credentials.Until":  {""},
		"AssumeRoleResponse.Roles.member[].Name":                 {"reader"},
		"AssumeRoleResponse.Roles.member[0].Name":                {"reader"},
		"AssumeRoleResponse.Roles.member[1].Name":                nil,
		"AssumeRoleResponse.Roles.member.Name":                   {"reader"},
		"AssumeRoleResponse.Tags.member[]":                       {"  a b ", "", "c"},
		"AssumeRoleResponse.Tags.member[2]":                      {"c"},
		"AssumeRoleResponse.Roles":                               nil,
		"AssumeRoleResult.Credentials.Id":                        nil,
	} {
		p, err := ParsePath(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Values(doc); !slices.Equal(got, want) {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
	items, _ := ParsePath("a[]")
	if got := items.Values(Doc{Body: DecodeAnswer(` {"a": "b"}`)}); got != nil {
		t.Errorf("in JSON one value is a list: %q", got)
	}
	for name, text := range map[string]string{
		"an element that is open": "<a><b></b>", "two ends": "<a></b>", "nothing": "", "no element": "<!-- a -->", "words": "a <b>",
		"an entity of its own": `<!DOCTYPE a [<!ENTITY e "x">]><a>&e;</a>`, "too deep": strings.Repeat("<a>", 65) + strings.Repeat("</a>", 65),
	} {
		if got := DecodeAnswer(text); got != nil {
			t.Errorf("%s is read as %v", name, got)
		}
	}
}
