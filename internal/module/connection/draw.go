package connection

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/setup"
)

// Draw is the text a person runs at the vendor ([module.Run]) as the program writes it now,
// from what value has of each field: field is the key's, whose row the text is
// ([Connection.Requirements]). Nothing is sent or kept. An error wrapping
// [setup.ErrUnusableInput] says what to do first.
func (c *Connection) Draw(ctx context.Context, field string, value func(string) string, read Lookup, by Means) (*setup.PublicView, error) {
	var of *module.Setting
	for _, s := range c.Module.Runs() {
		if s.Run.Key == field {
			of = s
		}
	}
	if of == nil {
		return nil, fmt.Errorf("connection: the %s module writes no text for %q", c.Module.Title, field)
	}
	held, there := c.stored(read, "", "company."+field)
	key, _ := held.(string)
	if !there || key == "" {
		return nil, setup.Unusable("Open the form again, so that Crewlet makes the key this text carries.")
	}
	typed := c.typedOver("company.", value, read)
	sender, err := c.caller(read, typed, nil)
	if err != nil {
		return nil, err
	}
	asker, err := by.Asker(c, sender, typed)
	if err != nil {
		return nil, err
	}
	if err = ready(ctx, asker); err != nil {
		return nil, err
	}
	answer, err := asker.Draw(ctx, of)
	run, failed := errors.AsType[*host.RunError](err)
	switch {
	case host.Unready(err):
		return nil, err
	case failed:
		return nil, setup.Unusable("The " + c.Module.Title + " module could not write this text: " + unstopped(run.Why) + ".")
	case err != nil:
		return nil, err
	case answer.Refused != nil:
		first := unstopped(answer.Refused.Said) + "."
		if remedy := unstopped(answer.Refused.Remedy); remedy != "" {
			first += " " + remedy + "."
		}
		return nil, setup.Unusable(first)
	}
	view, err := setup.PublicOf(key, answer.Text, string(of.Run.Language))
	if err != nil {
		return nil, fmt.Errorf("the %s module's text: %w", c.Module.Title, err)
	}
	view.DrawnFrom, view.Live = of.Run.From, true
	return view, nil
}
