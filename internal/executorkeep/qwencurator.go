package executorkeep

import (
	"errors"
	"strings"
)

// QwenSkillCurator is what Qwen Code's curator knows of the skills its review wrote
// (`.qwen/skill-curator.json` where a run starts): when it last looked, and of each skill, by its
// directory's name, when it was first seen and last used. It archives one no run used for 90 days. An
// entry is one skill's record, so two runs of one seat each land the skills they used.
//
// AN ENTRY'S TEXT IS A FILE OF ITS OWN, as a setting's is ([ClaudeSettings]). Join lays them out as
// Qwen Code does (measured, 0.28.4 and 0.35.1: two spaces, no newline at the end, the records after the
// version), the object of the records even where it holds none: without it the curator reads the file as
// broken, and stops (read). A file that has none merges whole.
var QwenSkillCurator Format = qwenSkillCurator{}

type qwenSkillCurator struct{}

func (qwenSkillCurator) Name() string { return "qwen_skill_curator" }

// The curator's members that Join places: the records, which are an entry each, and the one before them.
const (
	curatorVersion = "version"
	curatorSkills  = "skills"
)

func (qwenSkillCurator) Split(content string) ([]Entry, error) {
	file, err := readSettings(content)
	if err != nil {
		return nil, err
	}
	if records := file.member(curatorSkills); records == nil || records.kind != '{' {
		return nil, errors.New("not one JSON object with an object of the skills' records")
	}
	var out []Entry
	entry := func(key string, file *settingsValue) {
		out = append(out, Entry{Key: key, Text: strings.TrimSuffix(file.print(), "\n")})
	}
	for i, name := range file.names {
		held := file.values[i]
		if name != curatorSkills {
			entry(settingsKey(name, "-_", EntryKeyMaxBytes), objectOf(name, held))
			continue
		}
		for j, skill := range held.names {
			entry(name+"."+settingsKey(skill, "-_.", EntryKeyMaxBytes-len(name+".")), objectOf(name, objectOf(skill, held.values[j])))
		}
	}
	return out, nil
}

// Join is the entries in one file. Of two that name one skill the later holds.
func (qwenSkillCurator) Join(entries []Entry) string {
	file, records := &settingsValue{kind: '{'}, &settingsValue{kind: '{'}
	for _, e := range entries {
		one, err := readSettings(e.Text)
		if err != nil {
			continue // none Split gave
		}
		for i, name := range one.names {
			if name != curatorSkills {
				file.set(name, one.values[i])
			} else {
				for j, skill := range one.values[i].names {
					records.set(skill, one.values[i].values[j])
				}
			}
			if name == curatorVersion || name == curatorSkills {
				file.set(curatorSkills, records)
			}
		}
	}
	file.set(curatorSkills, records)
	return strings.TrimSuffix(file.print(), "\n")
}
