package module

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

// xmlBody is an XML document as a path reads it. AN ELEMENT IS AN OBJECT of those inside
// it, by their names without a namespace, and one with none inside is its text. Elements
// of one name are a list where they stand beside each other, and `[]` of a single one is
// that one, since a vendor that lists one thing writes no list. The document's own
// element is the first step (`AssumeRoleResponse.AssumeRoleResult.Credentials`).
// Attributes are not read.
type xmlBody map[string]any

// maxXMLDepth is how deep elements may stand in each other.
const maxXMLDepth = 64

// DecodeAnswer is a vendor's answer as a path reads it, in JSON or in XML, and nil where
// it is neither.
func DecodeAnswer(text string) any {
	if !strings.HasPrefix(strings.TrimLeft(text, "\ufeff \t\r\n"), "<") {
		return Decode(text)
	}
	if root, ok := decodeXML(text); ok {
		return root
	}
	return nil
}

// element is one that is open while a document is read.
type element struct {
	name   string
	text   strings.Builder
	inside map[string]any
}

// value is what a closed element is.
func (e *element) value() any {
	if e.inside != nil {
		return e.inside
	}
	if text := e.text.String(); strings.TrimSpace(text) != "" {
		return text
	}
	return ""
}

func (e *element) add(name string, v any) {
	if e.inside == nil {
		e.inside = map[string]any{}
	}
	switch before := e.inside[name].(type) {
	case nil:
		e.inside[name] = v
	case []any:
		e.inside[name] = append(before, v)
	default:
		e.inside[name] = []any{before, v}
	}
}

func decodeXML(text string) (xmlBody, bool) {
	dec := xml.NewDecoder(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	document := &element{}
	open := []*element{document}
	for {
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return document.inside, len(document.inside) > 0
		}
		if err != nil {
			return nil, false
		}
		top := open[len(open)-1]
		switch t := token.(type) {
		case xml.StartElement:
			if len(open) > maxXMLDepth {
				return nil, false
			}
			open = append(open, &element{name: t.Name.Local})
		case xml.EndElement:
			open = open[:len(open)-1]
			open[len(open)-1].add(top.name, top.value())
		case xml.CharData:
			top.text.Write(t)
		}
	}
}
