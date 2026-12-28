package org

import (
	"reflect"
	"testing"
)

// TestWhoDeclaresAScope holds a scope to all that wrote it down, in one spelling: a key
// with a typo in it is looked for where it stands, a member's own as well as the unit's.
func TestWhoDeclaresAScope(t *testing.T) {
	o := &Organization{
		Roles: []*Role{{Name: "Ada", Project: "ops"}, {Name: "Bo"}},
		Units: []*Unit{{Name: "Engineering", Project: " eng ", Space: "HANDBOOK",
			Roles:    []*Role{{Name: "Cy", Project: "ENG"}},
			Children: []*Unit{{Name: "Platform", Project: "Ops"}},
		}},
	}
	want := []Declared{{Scope: "ENG", By: []string{"Engineering", "Cy"}}, {Scope: "OPS", By: []string{"Platform", "Ada"}}}
	if got := o.Declares(ProjectScope); !reflect.DeepEqual(got, want) {
		t.Errorf("the projects are %+v, want %+v", got, want)
	}
	if got := o.Declares(SpaceScope); !reflect.DeepEqual(got, []Declared{{Scope: "HANDBOOK", By: []string{"Engineering"}}}) {
		t.Errorf("the spaces are %+v", got)
	}
	if got := (*Organization)(nil).Declares(ProjectScope); got != nil {
		t.Errorf("no chart declares %+v", got)
	}
}
