package api_test

import (
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// THE PAGES OF A NODE'S SETTINGS AND OF THE WHOLE FLEET'S READ EXACTLY WHAT THE ENGINE SENDS OF THEM: each interface member
// for member, and each closed set value for value, both ways. A class the page doesn't know is a setting it offers to change
// that the engine refuses.
//
// Mutations, each red: rename a field on one side alone; declare one that the engine leaves out as always there; add a
// class, a type, a source, a state or what tries a change to the engine alone; give the node longer to come back.
func TestTheDashboardReadsExactlyANodesSettings(t *testing.T) {
	t.Parallel()
	heldBothWays(t, "NodeSetting", reflect.TypeFor[config.Setting](), 11)
	heldBothWays(t, "NodeSettingInForce", reflect.TypeFor[config.SettingInForce](), 4)
	heldBothWays(t, "NodeSettingsRefusal", reflect.TypeFor[api.SettingsUnchanged](), 5)
	heldBothWays(t, "NodeSettingsChange", reflect.TypeFor[settingsfile.Change](), 10)
	heldBothWays(t, "NodeSettings", reflect.TypeFor[api.NodeSettings](), 7)
	heldBothWays(t, "NodeSettingsChanged", reflect.TypeFor[api.NodeSettingsChanged](), 7)
	heldBothWays(t, "NodeSettingMove", reflect.TypeFor[config.SettingMove](), 5)
	heldBothWays(t, "NodeSettingsByHand", reflect.TypeFor[config.HandChange](), 2)
	heldBothWays(t, "FleetSettings", reflect.TypeFor[api.FleetSettings](), 4)
	heldBothWays(t, "FilesSaid", reflect.TypeFor[engine.FilesSaid](), 11)
	heldBothWays(t, "FilesCounted", reflect.TypeFor[engine.FilesCounted](), 3)
	heldBothWays(t, "FilesAmount", reflect.TypeFor[coord.FilesAmount](), 2)
	heldBothWays(t, "FilesPassSaid", reflect.TypeFor[engine.FilesPassSaid](), 6)
	heldBothWays(t, "FilesEmptyingSaid", reflect.TypeFor[engine.FilesEmptyingSaid](), 3)
	heldBothWays(t, "FilesFoundSaid", reflect.TypeFor[engine.FilesFoundSaid](), 2)
	heldBothWays(t, "FleetSetting", reflect.TypeFor[api.FleetSetting](), 12)
	heldBothWays(t, "FleetSettingSaid", reflect.TypeFor[engine.FleetSettingSaid](), 9)
	heldBothWays(t, "FleetSettingsSet", reflect.TypeFor[api.FleetSettingsSet](), 3)
	heldBothWays(t, "FleetSettingsChanged", reflect.TypeFor[api.FleetSettingsChanged](), 6)

	tree := clientsource.Tree(t)
	holdStrings(t, tree, "SETTING_CLASSES", backendNames(config.SettingClasses()), "class of a setting")
	holdStrings(t, tree, "SETTING_TYPES", backendNames(config.SettingTypes()), "type of a setting")
	holdStrings(t, tree, "SETTING_SOURCES", backendNames(config.SettingSources()), "source of a setting")
	holdStrings(t, tree, "SETTINGS_CHANGE_STATES", backendNames(settingsfile.ChangeStates()), "state of a change")
	holdStrings(t, tree, "SETTINGS_TRIERS", backendNames(engine.SettingsTriers()), "way a change is tried")
	if says := clientMillis(t, tree, "SETTINGS_TRIAL_MS"); says != engine.NodeReturnWait() {
		t.Errorf("the dashboard says that a node goes back to the settings it had after %s, and it does after %s", says,
			engine.NodeReturnWait())
	}
}
