// Package jsonwhole is the one rule a message that makes its reader act is
// read by: whole, or refused naming the first member the reader's build does
// not declare.
//
// internal/estate, internal/sandbox and internal/browser/screen each wrote the
// rule out for its own requests, three copies to drift apart unseen
// (ADR-0008), so it is written here once and every reader imports it.
//
// A rolling upgrade mixes builds, and a reader that decoded a newer build's
// request as json.Unmarshal does would act on it without each member it does
// not declare: as something its writer never asked for, with nothing said. So
// such a reader decodes under [Rule]: json.Unmarshal's own defaults
// ([json.DefaultOptionsV1]), refusing every member no field declares, at any
// depth, as a [jsonv2.SemanticError] naming it by its JSON pointer, where
// DisallowUnknownFields says only the member's own name. A map's keys and a
// raw value's inside are data, never members.
//
// THE DECODER ALONE SAYS WHAT IS DECLARED: case-insensitive names, promoted
// fields and `-` tags are its answer, never a list of names kept beside the
// fields, so no reader can disagree with the decode it acts on. A type that
// decodes itself is held to the rule only through UnmarshalJSONFrom calling
// [jsonv2.UnmarshalDecode] with no options of its own: an UnmarshalJSON's
// json.Unmarshal starts again from the defaults, and drops what it does not
// declare.
//
// Not internal/jsoncarry, which carries a record's unknown members through a
// build that republishes it: this refuses a request's. A leaf over the
// standard library.
package jsonwhole

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
)

// Rule decodes a message as json.Unmarshal would, and stops at the first
// member no field declares with a [jsonv2.SemanticError] wrapping
// [jsonv2.ErrUnknownName] at the member's JSON pointer.
var Rule = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.RejectUnknownMembers(true),
	json.ReportErrorsWithLegacySemantics(false))

// FirstUndeclared is the JSON pointer of the first member data holds, in the
// order it holds them, that T does not declare at any depth, or "" for none:
// data decoded under [Rule] into a new T, so nothing of the caller's is
// written. Where the decoder meets another fault first (no JSON, a value its
// field cannot hold) it is "" too, and the caller's own decode refuses data.
// T is the fields alone: a type whose UnmarshalJSON asks this names a type
// declared without that method, or the decode would call it again.
func FirstUndeclared[T any](data []byte) string {
	var semantic *jsonv2.SemanticError
	if err := jsonv2.Unmarshal(data, new(T), Rule); errors.As(err, &semantic) &&
		errors.Is(err, jsonv2.ErrUnknownName) {
		return string(semantic.JSONPointer)
	}
	return ""
}
