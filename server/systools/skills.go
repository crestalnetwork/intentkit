package systools

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-yaml"

	"github.com/crestalnetwork/intentkit/server/bus"
	"github.com/crestalnetwork/intentkit/server/models"
	"github.com/crestalnetwork/intentkit/server/textutil"
	"github.com/crestalnetwork/intentkit/server/tool"
)

// System skills ship with the code: a single skills/<file>.md, or a
// directory skills/<dir>/ with SKILL.md plus one <section>.md per section.
// Every file starts with YAML front matter (name/description; sections only
// description).
//
//go:embed skills
var skillsFS embed.FS

type skillSection struct {
	Name, Description, Content string
}

type systemSkill struct {
	Name, Description, Content string
	Sections                   []skillSection
}

var (
	systemSkillsOnce sync.Once
	systemSkills     map[string]*systemSkill
)

// SystemSkills returns the embedded system skills by name.
func SystemSkills() map[string]*systemSkill {
	systemSkillsOnce.Do(func() { systemSkills = loadSystemSkills(skillsFS) })
	return systemSkills
}

// SystemSkillNames lists the system skills, sorted.
func SystemSkillNames() []string {
	var names []string
	for n := range SystemSkills() {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func parseSkillFile(fsys fs.FS, p string) (name, desc, body string, err error) {
	b, err := fs.ReadFile(fsys, p)
	if err != nil {
		return "", "", "", err
	}
	raw, body, err := textutil.SplitFrontMatter(string(b))
	if err != nil {
		return "", "", "", err
	}
	var meta map[string]any
	if err := yaml.Unmarshal([]byte(raw), &meta); err != nil {
		return "", "", "", err
	}
	name, _ = meta["name"].(string)
	desc, _ = meta["description"].(string)
	return strings.TrimSpace(name), strings.Join(strings.Fields(desc), " "), body, nil
}

func loadSystemSkills(fsys fs.FS) map[string]*systemSkill {
	out := map[string]*systemSkill{}
	entries, err := fs.ReadDir(fsys, "skills")
	if err != nil {
		return out
	}
	for _, e := range entries {
		var sk *systemSkill
		if e.IsDir() {
			dir := path.Join("skills", e.Name())
			name, desc, body, err := parseSkillFile(fsys, path.Join(dir, "SKILL.md"))
			if err != nil || name == "" || desc == "" {
				continue
			}
			sk = &systemSkill{Name: name, Description: desc, Content: body}
			files, _ := fs.ReadDir(fsys, dir)
			for _, f := range files {
				if f.IsDir() || f.Name() == "SKILL.md" || path.Ext(f.Name()) != ".md" {
					continue
				}
				_, sdesc, sbody, err := parseSkillFile(fsys, path.Join(dir, f.Name()))
				if err != nil || sdesc == "" {
					continue
				}
				sk.Sections = append(sk.Sections, skillSection{
					Name: strings.TrimSuffix(f.Name(), ".md"), Description: sdesc, Content: sbody,
				})
			}
		} else if path.Ext(e.Name()) == ".md" {
			name, desc, body, err := parseSkillFile(fsys, path.Join("skills", e.Name()))
			if err != nil || name == "" || desc == "" {
				continue
			}
			sk = &systemSkill{Name: name, Description: desc, Content: body}
		}
		if sk != nil {
			if _, dup := out[sk.Name]; !dup {
				out[sk.Name] = sk
			}
		}
	}
	return out
}

// catalogEntry is a skill as listed in the prompt.
type catalogEntry struct{ Name, Description string }

// teamCatalog caches team skill briefs briefly.
var teamCatalog = struct {
	mu    sync.Mutex
	items map[string]teamCatalogItem
}{items: map[string]teamCatalogItem{}}

type teamCatalogItem struct {
	at     time.Time
	skills []models.TeamSkill
}

const teamCatalogTTL = time.Minute

func teamSkills(ctx context.Context, s *tool.Scope, teamID string) ([]models.TeamSkill, error) {
	teamCatalog.mu.Lock()
	item, ok := teamCatalog.items[teamID]
	teamCatalog.mu.Unlock()
	if ok && time.Since(item.at) < teamCatalogTTL {
		return item.skills, nil
	}
	skills, err := models.ListTeamSkillBriefs(ctx, s.Env.DB, teamID)
	if err != nil {
		return nil, err
	}
	teamCatalog.mu.Lock()
	if len(teamCatalog.items) > 10_000 {
		teamCatalog.items = map[string]teamCatalogItem{}
	}
	teamCatalog.items[teamID] = teamCatalogItem{at: time.Now(), skills: skills}
	teamCatalog.mu.Unlock()
	return skills, nil
}

// skillsBus carries skill catalog invalidations between instances; set
// once by UseBus before serving.
var skillsBus *bus.Bus

const skillsTopic = "team-skills"

// UseBus shares skill catalog and memory invalidations with other instances.
func UseBus(b *bus.Bus) {
	skillsBus = b
	b.On(skillsTopic, dropTeamSkills)
	b.On(memoryTopic, memoryBlocks.dropAgent)
}

// InvalidateTeamSkills drops a team's cached skill catalog after a write,
// here and on the other instances.
func InvalidateTeamSkills(teamID string) {
	dropTeamSkills(teamID)
	skillsBus.Publish(context.Background(), skillsTopic, teamID)
}

// dropTeamSkills forgets a team's catalog ("" for every team).
func dropTeamSkills(teamID string) {
	teamCatalog.mu.Lock()
	defer teamCatalog.mu.Unlock()
	if teamID == "" {
		clear(teamCatalog.items)
		return
	}
	delete(teamCatalog.items, teamID)
}

// agentSkills resolves the skills the agent may load, in configured order:
// system skills first, then the agent's own team's skills. Names that no
// longer resolve are ignored.
func agentSkills(ctx context.Context, s *tool.Scope) ([]catalogEntry, error) {
	a := s.Agent
	if a.TeamID == nil || !a.Skills.Valid || len(a.Skills.Data) == 0 {
		return nil, nil
	}
	team, err := teamSkills(ctx, s, *a.TeamID)
	if err != nil {
		return nil, err
	}
	sys := SystemSkills()
	var out []catalogEntry
	seen := map[string]bool{}
	for _, name := range a.Skills.Data {
		if seen[name] {
			continue
		}
		seen[name] = true
		if sk, ok := sys[name]; ok {
			out = append(out, catalogEntry{Name: name, Description: sk.Description})
			continue
		}
		if i := slices.IndexFunc(team, func(t models.TeamSkill) bool { return t.Name == name }); i >= 0 {
			out = append(out, catalogEntry{Name: name, Description: team[i].Description})
		}
	}
	return out, nil
}

// excerpt collapses whitespace and cuts to n runes.
func excerpt(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func skillsSection(ctx context.Context, s *tool.Scope) (string, error) {
	skills, err := agentSkills(ctx, s)
	if err != nil || len(skills) == 0 {
		return "", err
	}
	var b strings.Builder
	b.WriteString("## Skills\n\n")
	b.WriteString("Skills are instruction packs you load on demand. When a task " +
		"matches a skill's description, call `load_skill` with its name " +
		"before you start the task, then follow the loaded instructions. " +
		"Load only the skills the current task needs. Don't reload a skill " +
		"whose content is still in this conversation, but load it again if " +
		"earlier context was compacted and you no longer see it.\n\n")
	for _, sk := range skills {
		fmt.Fprintf(&b, "- `%s`: %s\n", sk.Name, excerpt(sk.Description, 300))
	}
	b.WriteString("\n")
	return b.String(), nil
}

type loadSkillInput struct {
	Name    string `json:"name" description:"The skill's name, exactly as listed in your Skills section."`
	Section string `json:"section,omitempty" description:"For a layered skill, the section to load, exactly as listed at the end of the skill's top level. Omit to load the top level."`
}

var loadSkill = tool.New(tool.Spec{
	Name:  "load_skill",
	Title: "Load Skill",
	Description: "Load the full instructions of a skill listed in your Skills section. " +
		"Call it before starting a task that matches the skill's description, " +
		"then follow the returned instructions. A layered skill's top level " +
		"ends with a list of sections; load one with `section`.",
	Parallel: true,
}, func(ctx context.Context, in loadSkillInput) (tool.Result, error) {
	s := tool.ScopeFrom(ctx)
	name, section := strings.TrimSpace(in.Name), strings.TrimSpace(in.Section)
	content, found, err := loadAgentSkill(ctx, s, name, section)
	if err != nil {
		return tool.Result{}, err
	}
	if !found {
		skills, _ := agentSkills(ctx, s)
		names := make([]string, len(skills))
		for i, sk := range skills {
			names[i] = "`" + sk.Name + "`"
		}
		avail := strings.Join(names, ", ")
		if avail == "" {
			avail = "(none)"
		}
		return tool.Result{}, fmt.Errorf("no skill named `%s` is available to you. Available skills: %s", name, avail)
	}
	attr := ""
	if section != "" {
		attr = fmt.Sprintf(` section="%s"`, section)
	}
	return tool.Text(fmt.Sprintf("<skill name=\"%s\"%s>\n%s\n</skill>\n\nFollow the instructions of this skill for the current task.", name, attr, content)), nil
})

func loadAgentSkill(ctx context.Context, s *tool.Scope, name, section string) (string, bool, error) {
	a := s.Agent
	if a.TeamID == nil || !a.Skills.Valid || !slices.Contains(a.Skills.Data, name) {
		return "", false, nil
	}
	if sk, ok := SystemSkills()[name]; ok {
		c, err := renderSkill(name, sk.Content, sk.Sections, section)
		return c, true, err
	}
	sk, err := models.GetTeamSkill(ctx, s.Env.DB, *a.TeamID, name)
	if err != nil || sk == nil {
		return "", false, err
	}
	c, err := renderSkill(name, sk.Content, nil, section)
	return c, true, err
}

func renderSkill(name, content string, sections []skillSection, section string) (string, error) {
	if section == "" {
		if len(sections) == 0 {
			return content, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n\n## Sections\n\nLoad a section with `load_skill` (name `%s`, plus the section name) when the task needs it:\n\n", content, name)
		for _, s := range sections {
			fmt.Fprintf(&b, "- `%s`: %s\n", s.Name, s.Description)
		}
		return b.String(), nil
	}
	for _, s := range sections {
		if s.Name == section {
			return s.Content, nil
		}
	}
	if len(sections) == 0 {
		return "", fmt.Errorf("skill `%s` has no sections", name)
	}
	listed := make([]string, len(sections))
	for i, s := range sections {
		listed[i] = "`" + s.Name + "`"
	}
	return "", fmt.Errorf("skill `%s` has no section `%s`. Sections: %s", name, section, strings.Join(listed, ", "))
}
