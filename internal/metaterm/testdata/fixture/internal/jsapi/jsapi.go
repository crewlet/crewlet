// Package jsapi stands in for the engine's API addresses.
package jsapi

type API struct{}

func (a API) Subject(s string) (string, error) { return s, nil }

func (a API) Named() bool { return true }
