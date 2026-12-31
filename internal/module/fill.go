package module

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// Values gives what stands in a place: a string, a bool, a number ([json.Number]
// or float64), a list of them ([]any), or what an agent was given (map[string]any).
// False is a place with nothing in it.
type Values func(place string) (any, bool, error)

// Missing is a place that has to hold something and holds nothing: a setting
// nobody filled in yet, or a kept value nothing brought yet.
type Missing struct{ Place string }

// OfBase reports a place that is filled in where the module itself is connected, and not
// at the product's connection that lacks it.
func (e *Missing) OfBase() bool { return strings.HasPrefix(e.Place, "base.") }

// Error names the place, and never what else stands beside it.
func (e *Missing) Error() string { return "{" + e.Place + "} has no value" }

// Text is the template filled, and false where it is one place with nothing in
// it: what it stands in is then left out. Among other words a place has to hold
// something, since `Bearer ` alone is not a request anybody meant to send.
func (t Template) Text(values Values) (string, bool, error) {
	if place, only := t.Only(); only {
		v, ok, err := values(place)
		if err != nil || !ok || v == nil {
			return "", false, err
		}
		s, ok := scalarText(v)
		if !ok {
			return "", false, fmt.Errorf("{%s} is a list or an object, where one value goes", place)
		}
		return s, true, nil
	}
	s, err := t.Fill(values.text)
	return s, err == nil, err
}

// text is the one value at a place, as text.
func (values Values) text(place string) (string, error) {
	v, ok, err := values(place)
	switch {
	case err != nil:
		return "", err
	case !ok || v == nil:
		return "", &Missing{Place: place}
	}
	s, ok := scalarText(v)
	if !ok {
		return "", errors.New("a list or an object cannot stand inside other words")
	}
	return s, nil
}

// All is every value of a field: the one it holds, or each item where it is a
// place holding a list, which a query and a form send as the field repeated.
func (f Field) All(values Values) ([]string, error) {
	if place, only := f.Value.Only(); only {
		v, ok, err := values(place)
		if err != nil || !ok {
			return nil, err
		}
		if items, isList := v.([]any); isList {
			var out []string
			for _, item := range items {
				s, ok := scalarText(item)
				if !ok {
					return nil, fmt.Errorf("{%s} holds more than plain values", place)
				}
				out = append(out, s)
			}
			return out, nil
		}
	}
	s, ok, err := f.Value.Text(values)
	if err != nil || !ok {
		return nil, err
	}
	return []string{s}, nil
}

// Address is the template as a URL, every value held to where it stands: in a
// host it is part of a name, in a path one segment, and in a query one value.
// What fills a place so never adds a segment, a parameter or another host to
// what the definition wrote, whoever chose it.
func (t Template) Address(values Values) (string, error) {
	const (
		start = iota
		host
		path
		query
	)
	var out strings.Builder
	where, hostAt := start, 0
	for _, p := range t.parts {
		if p.place == "" {
			words := p.words
			if where == start {
				words = strings.TrimPrefix(words, "https://")
				out.WriteString("https://")
				where, hostAt = host, out.Len()
			}
			out.WriteString(words)
			if where == host && strings.ContainsAny(words, "/?") {
				where = path
			}
			if where == path && strings.Contains(words, "?") {
				where = query
			}
			continue
		}
		v, err := values.text(p.place)
		if err == nil && v == "" {
			err = &Missing{Place: p.place}
		}
		if err == nil {
			switch where {
			case start:
				v, err = base(v)
				where = path
			case host:
				v = strings.ToLower(v)
				if strings.ContainsFunc(v, notInHost) {
					err = errors.New("is no part of a host's name")
				}
			case path:
				v = url.PathEscape(v)
			case query:
				v = url.QueryEscape(v)
			}
		}
		if err != nil {
			return "", fmt.Errorf("filling {%s}: %w", p.place, err)
		}
		out.WriteString(v)
	}
	filled := out.String()
	if hostAt > 0 && !isHostName(hostIn(filled[hostAt:])) {
		return "", fmt.Errorf("%s has a host that is no name", t)
	}
	road, _, _ := strings.Cut(filled, "?")
	plain, err := url.PathUnescape(road)
	if err != nil {
		return "", fmt.Errorf("%s: %w", t, err)
	}
	if Steps(plain) {
		return "", fmt.Errorf("%s has a part of its path that is only dots", t)
	}
	return filled, nil
}

// Steps reports whether a path, with nothing in it escaped any more, has a part that is
// only dots. A server may take that for a step up the path, and so read another address
// than the one that was written, or judged. AN ESCAPED SLASH ENDS A PART TOO: nginx, for
// one, reads what is escaped before it looks for steps.
func Steps(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), func(part string) bool { return part == "." || part == ".." })
}

// Base is the address that a host, as [Definition.Hosts] has them, comes to: its
// scheme and name, and the path of a url setting that has one, with no slash at its
// end.
//
// FILLED AS A REQUEST'S ADDRESS IS, so an answer in a host is part of a name and
// can't end one: "evil.example/x" would.
func (t Template) Base(values Values) (string, error) {
	if _, whole := t.Only(); !whole {
		t = Template{parts: slices.Concat([]part{{words: "https://"}}, t.parts)}
	}
	return t.Address(values)
}

// Theirs reports whether a person of the company gave the address that t begins with, which
// may then lie in a network of their own.
//
// A DEFAULT IS NOT GIVEN BY ANYBODY THERE, and neither is an answer that only repeats it:
// the module's author chose it, as they chose a host that is written out.
func (d *Definition) Theirs(t Template, values Values) (bool, error) {
	if len(t.parts) == 0 || t.parts[0].place == "" {
		return false, nil
	}
	place := t.parts[0].place
	s, _ := d.Find(place)
	if s == nil || s.Kind != SettingURL {
		return false, nil
	}
	answer, err := values.text(place)
	if err == nil {
		answer, err = base(answer)
	}
	if err != nil {
		return false, fmt.Errorf("{%s}: %w", place, err)
	}
	return s.Default == "" || answer != ownAddress(s.Default), nil
}

// ownAddress is a default as [base] has an address, and "" where a setting can't have it:
// what an author writes is reached over TLS, wherever it stands.
func ownAddress(s string) string {
	address, err := base(s)
	host, secure := strings.CutPrefix(address, "https://")
	if err != nil || !secure || !isHostName(hostIn(host)) {
		return ""
	}
	return address
}

// base is an address a person gave, as what an address begins with.
func base(s string) (string, error) {
	u, err := url.Parse(s)
	switch {
	case err != nil, u.Scheme != "https" && u.Scheme != "http", u.Host == "":
		return "", errors.New("is no address beginning with https:// or http://")
	case u.User != nil, u.RawQuery != "" || u.ForceQuery, u.Fragment != "":
		return "", errors.New("is more than an address: it has a user, a query or a fragment")
	}
	return strings.TrimRight(u.Scheme+"://"+strings.ToLower(u.Host)+u.EscapedPath(), "/"), nil
}

// hostIn is the host at the front of an address without its scheme.
func hostIn(rest string) string {
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		return rest[:end]
	}
	return rest
}

// notInHost reports a character no part of a host's name has.
func notInHost(r rune) bool {
	return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '.'
}

// Find is what a place names: a setting, or a kept value. It is neither for a
// place the engine fills itself (`agent.handle`) and for a request's own.
func (d *Definition) Find(place string) (*Setting, *Keep) {
	of, name, _ := strings.Cut(valuePlace(place), ".")
	p := d.party(of)
	if p == nil {
		return nil, nil
	}
	if i := slices.IndexFunc(p.Settings, func(s Setting) bool { return s.Name == name }); i >= 0 {
		return &p.Settings[i], nil
	}
	if i := slices.IndexFunc(p.Keeps, func(k Keep) bool { return k.Name == name }); i >= 0 {
		return nil, &p.Keeps[i]
	}
	return nil, nil
}

// addressHost is what follows an address in a place for its host alone, with the port
// where it has one (`{company.url.host}`): what a command line tool or a registry's file
// calls the server it signs in to.
const addressHost = "host"

// valuePlace is a place without what may follow the value's own name: a part of
// a credential, a key's public half, the host of an address, a part of a text, or what a
// choice's answer also stands for.
func valuePlace(place string) string {
	of, name, _ := strings.Cut(place, ".")
	name, _, _ = strings.Cut(name, ".")
	return of + "." + name
}

// Issued is the credential fetched for a place, nil where none is, the place of
// all of it, and the name of the part the place names, if it names one.
func (d *Definition) Issued(place string) (i *Issued, all, part string) {
	_, kept := d.Find(place)
	if kept == nil || kept.Issued == nil {
		return nil, place, ""
	}
	all = valuePlace(place)
	return kept.Issued, all, strings.TrimPrefix(place[len(all):], ".")
}

// UsesUp reports whether making check may use up a value that works once ([Issued.Next]):
// where it goes out with a credential that is fetched with one. A program may sign as any
// auth.
func (d *Definition) UsesUp(check *Check) bool {
	switch {
	case check == nil:
		return false
	case !check.Asks():
		return d.usesUp(&check.Request)
	}
	return slices.ContainsFunc(d.Auths, func(a Auth) bool { return d.usesUp(&Request{As: a.Name}) })
}

func (d *Definition) usesUp(r *Request) bool {
	places := r.Places()
	for i := range d.Auths {
		if d.Auths[i].Name == r.As {
			places = append(places, d.Auths[i].Places()...)
		}
	}
	return slices.ContainsFunc(places, func(place string) bool {
		i, all, _ := d.Issued(place)
		of := d
		if strings.HasPrefix(all, baseHalf.String()+".") {
			of = d.Base
		}
		return i != nil && (i.Spends() || of.usesUp(&i.Request))
	})
}

// party is the half a place begins with, nil for a place in neither.
func (d *Definition) party(of string) *Party {
	switch {
	case of == companyHalf.String():
		return &d.Company
	case of == baseHalf.String() && d.Base != nil:
		return &d.Base.Company
	case of == agentHalf.String() && d.Agent != nil:
		return &d.Agent.Party
	}
	return nil
}

// Secret reports whether what a place names is a secret.
func (d *Definition) Secret(place string) bool {
	s, k := d.Find(place)
	return s != nil && s.Kind == SettingSecret || k != nil && k.Secret && !k.Make.shows(place)
}

// shows reports a place that is a public half of what this form makes.
func (m Make) shows(place string) bool {
	return m.Pair() && slices.Contains(m.Publics(), strings.TrimPrefix(place[len(valuePlace(place)):], "."))
}

// Value is what stands in a place, worked out from what a person filled in and
// what the engine keeps, which stored gives by its own name (`company.region`).
// It gives a setting its default and its kind's own type, a choice's further value
// (`company.region.files`) what the answer stands for, [addressHost] an address's, a named
// group of a text's or a kept value's pattern that part of it, a public half of a made key
// that half, and an agent's short name its handle's.
//
// A SETTING THAT IS NOT ASKED HAS NO VALUE, whatever is still stored for it: an
// earlier answer's key would else go on signing requests.
func (d *Definition) Value(place string, stored Values) (any, bool, error) {
	s, k := d.Find(place)
	if k != nil && k.Make.shows(place) {
		whole := valuePlace(place)
		v, ok, err := stored(whole)
		if text, _ := v.(string); ok && err == nil {
			if v, err = k.Make.Public(text, place[len(whole)+1:]); err != nil {
				err = fmt.Errorf("{%s}: %w", place, err)
			}
		}
		return v, ok && err == nil, err
	}
	if whole := valuePlace(place); k != nil && k.Shape != nil && place != whole {
		v, ok, err := stored(whole)
		text, _ := v.(string)
		if !ok || err != nil {
			return nil, false, err
		}
		part, is := k.Shape.part(text, place[len(whole)+1:])
		return part, is, nil
	}
	if place == agentHalf.String()+".short" {
		handle, ok, err := stored(agentHalf.String() + ".handle")
		text, _ := handle.(string)
		return Short(text), ok && err == nil, err
	}
	if s == nil {
		return stored(place)
	}
	of, name, _ := strings.Cut(place, ".")
	return d.party(of).value(name, func(name string) (any, bool, error) { return stored(of + "." + name) })
}

// value is [Definition.Value] of one of the party's settings, by its own name.
func (p *Party) value(name string, stored Values) (any, bool, error) {
	name, further, isFurther := strings.Cut(name, ".")
	s := &p.Settings[slices.IndexFunc(p.Settings, func(s Setting) bool { return s.Name == name })]
	if asked, err := p.asked(s, stored); err != nil || !asked {
		return nil, false, err
	}
	v, ok, err := stored(s.Name)
	if err != nil {
		return nil, false, err
	}
	if !ok || v == nil || v == "" {
		if s.Kind == SettingToggle {
			return s.Default == "true", true, nil
		}
		if s.Default == "" {
			return nil, false, nil
		}
		v = s.Default
	}
	switch s.Kind {
	case SettingToggle:
		return v == true || v == "true", true, nil
	case SettingList:
		items := listOf(v)
		return items, len(items) > 0, nil
	case SettingAgent:
		if s.None != "" && v == NoAgent {
			return nil, false, nil
		}
	case SettingURL:
		if isFurther {
			text, _ := scalarText(v)
			address, err := base(text)
			if err != nil {
				return nil, false, fmt.Errorf("%s %w", s.Label, err)
			}
			_, rest, _ := strings.Cut(address, "://")
			return hostIn(rest), true, nil
		}
	case SettingText:
		if isFurther {
			text, _ := scalarText(v)
			part, ok := s.Shape.part(text, further)
			return part, ok, nil
		}
	case SettingChoice:
		i := slices.IndexFunc(s.Options, func(o Option) bool { return o.Value == v })
		if i < 0 {
			return nil, false, fmt.Errorf("%s holds %q, which is none of its options", s.Label, v)
		}
		if isFurther {
			w, ok := s.Options[i].with(further)
			return w, ok, nil
		}
	}
	return v, true, nil
}

// Asked reports whether what a place names is asked for, by the answers to the
// other settings, which stored gives as [Definition.Value] has them. What is no
// setting always is.
func (d *Definition) Asked(place string, stored Values) (bool, error) {
	s, _ := d.Find(place)
	if s == nil {
		return true, nil
	}
	of, _, _ := strings.Cut(place, ".")
	return d.party(of).asked(s, func(name string) (any, bool, error) { return stored(of + "." + name) })
}

// asked reports whether a setting is asked, by the answers to the others.
func (p *Party) asked(s *Setting, stored Values) (bool, error) {
	if s.Only == nil {
		return true, nil
	}
	on, ok, err := p.value(s.Only.Setting, stored)
	if err != nil || !ok {
		return false, err
	}
	answer, _ := scalarText(on)
	return slices.Contains(s.Only.Is, answer), nil
}

// Served reports whether agents have the vendor's server s, by the answer that it rests on,
// which values gives as [Definition.Value] has it.
func (d *Definition) Served(s *Server, values Values) (bool, error) {
	if s.Only == nil {
		return true, nil
	}
	v, ok, err := values(s.Only.Setting)
	if err != nil || !ok {
		return false, err
	}
	answer, _ := scalarText(v)
	if on, _ := d.Find(s.Only.Setting); on != nil && on.Kind == SettingURL {
		if answer, err = base(answer); err != nil {
			return false, err
		}
	}
	return slices.Contains(s.Only.Is, answer), nil
}

// listOf is a stored list as [Values] hands one over.
func listOf(v any) []any {
	switch v := v.(type) {
	case []any:
		return v
	case []string:
		out := make([]any, len(v))
		for i, s := range v {
			out[i] = s
		}
		return out
	}
	return []any{v}
}
