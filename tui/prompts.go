// Package tui provides inline interactive terminal prompts using charmbracelet/huh and lipgloss.
package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/discover"
	"github.com/xchacha20-poly1305/anskills/source"
)

// MainAction represents an action chosen from the interactive main menu.
type MainAction string

const (
	ActionAdd        MainAction = "add"
	ActionList       MainAction = "list"
	ActionTarget     MainAction = "target"
	ActionUpdate     MainAction = "update"
	ActionRemove     MainAction = "remove"
	ActionSync       MainAction = "sync"
	ActionAutoUpdate MainAction = "auto-update"
	ActionBuiltin    MainAction = "builtin"
	ActionConfig     MainAction = "config"
	ActionQuit       MainAction = "quit"
)

// SourceKind identifies whether an interactive add uses a Git/local source or a CLI command.
type SourceKind string

const (
	SourceKindRepo    SourceKind = "repo"
	SourceKindCommand SourceKind = "command"
)

// CommandPromptResult captures the command string and capture mode chosen interactively.
type CommandPromptResult struct {
	Shell string
	Mode  source.CommandMode
}

// TargetAction represents an operation chosen in the interactive target manager.
type TargetAction string

const (
	TargetActionSet     TargetAction = "set"
	TargetActionAddPath TargetAction = "add-path"
	TargetActionRemove  TargetAction = "remove"
	TargetActionDeploy  TargetAction = "deploy"
)

// TargetChoice represents a selectable target or custom path entry in interactive prompts.
type TargetChoice struct {
	Label    string
	Value    string
	IsCustom bool
	Selected bool
}

// ScopeSelection captures the user's chosen installation scope and destination targets or paths.
type ScopeSelection struct {
	Scope       config.Scope
	Targets     []string
	CustomPaths []string
	Mode        string
}

// InstalledItem represents an installed skill entry shown in interactive selection prompts.
type InstalledItem struct {
	ID      string
	Name    string
	Scope   string
	Source  string
	Targets string
	Dirty   bool
}

var (
	headerStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("63"))
	subtleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
)

func formTheme() *huh.Theme {
	return huh.ThemeCharm()
}

// PickMainAction displays an inline menu of top-level anskills actions.
func PickMainAction() (MainAction, error) {
	action := ActionAdd
	field := huh.NewSelect[MainAction]().
		Title(headerStyle.Render("anskills")).
		Description(subtleStyle.Render("Choose an action")).
		Value(&action).
		Options(
			huh.NewOption("Add skills from repository, path, or CLI command", ActionAdd),
			huh.NewOption("List installed skills", ActionList),
			huh.NewOption("Manage targets for installed skills", ActionTarget),
			huh.NewOption("Update installed skills", ActionUpdate),
			huh.NewOption("Remove installed skills", ActionRemove),
			huh.NewOption("Sync skills from lockfile or store", ActionSync),
			huh.NewOption("Configure automatic updates", ActionAutoUpdate),
			huh.NewOption("Install or inspect built-in skills", ActionBuiltin),
			huh.NewOption("Show configuration and paths", ActionConfig),
			huh.NewOption("Quit", ActionQuit),
		)

	if err := runInlineField(field); err != nil {
		return "", err
	}
	return action, nil
}

// PromptSource prompts the user for a skill repository specifier or git URL.
func PromptSource(defaultProvider string) (string, error) {
	var source string
	desc := "Enter a git repository, shorthand, or local path"
	if strings.TrimSpace(defaultProvider) != "" {
		desc = fmt.Sprintf("Default provider: %s", strings.TrimSpace(defaultProvider))
	}

	field := huh.NewInput().
		Title("Skill source").
		Description(subtleStyle.Render(desc)).
		Placeholder("owner/repo, gitlab:owner/repo, or full git URL").
		Value(&source).
		Validate(func(s string) error {
			if strings.TrimSpace(s) == "" {
				return errors.New("source cannot be empty")
			}
			return nil
		})

	if err := runInlineField(field); err != nil {
		return "", err
	}
	return strings.TrimSpace(source), nil
}

// SelectSourceKind asks whether to add skills from a Git repository/local path
// or from a local CLI command.
func SelectSourceKind() (SourceKind, error) {
	kind := SourceKindRepo
	field := huh.NewSelect[SourceKind]().
		Title("Skill source type").
		Description(subtleStyle.Render("Choose where to load skills from")).
		Value(&kind).
		Options(
			huh.NewOption("Git repository, URL, or local path", SourceKindRepo),
			huh.NewOption("CLI command (e.g. gh, nlm, uvx hf, android)", SourceKindCommand),
		)

	if err := runInlineField(field); err != nil {
		return "", err
	}
	return kind, nil
}

// PromptCommandSource prompts for a CLI command and output capture mode.
func PromptCommandSource() (CommandPromptResult, error) {
	mode := source.CommandModeDir
	modeField := huh.NewSelect[source.CommandMode]().
		Title("Command capture mode").
		Description(subtleStyle.Render("Choose how the CLI outputs skills")).
		Value(&mode).
		Options(
			huh.NewOption("Directory / cwd (supports {dir} placeholder and .zip fallback)", source.CommandModeDir),
			huh.NewOption("Stdout (command prints SKILL.md directly to stdout)", source.CommandModeStdout),
			huh.NewOption("Isolated HOME (overrides HOME & CLAUDE_CONFIG_DIR to temp dir)", source.CommandModeHome),
		)

	if err := runInlineField(modeField); err != nil {
		return CommandPromptResult{}, err
	}

	var shellCmd string
	placeholder := "nlm skill install agents --level project  or  uvx hf skills add --dest {dir}"
	if mode == source.CommandModeStdout {
		placeholder = "nlm skill show  or  uvx hf skills preview"
	} else if mode == source.CommandModeHome {
		placeholder = "my-cli skills install --global"
	}

	cmdField := huh.NewInput().
		Title("CLI command").
		Description(subtleStyle.Render("Shell command to run (use {dir} for temp output directory)")).
		Placeholder(placeholder).
		Value(&shellCmd).
		Validate(func(s string) error {
			if strings.TrimSpace(s) == "" {
				return errors.New("command cannot be empty")
			}
			return nil
		})

	if err := runInlineField(cmdField); err != nil {
		return CommandPromptResult{}, err
	}

	return CommandPromptResult{
		Shell: strings.TrimSpace(shellCmd),
		Mode:  mode,
	}, nil
}

// ConfirmSyncCommands displays the exact lockfile commands and asks for explicit approval.
func ConfirmSyncCommands(commands []string) (bool, error) {
	var b strings.Builder
	b.WriteString("anskills.lock.json contains command-sourced skills that will execute:\n")
	for _, c := range commands {
		b.WriteString("  - ")
		b.WriteString(c)
		b.WriteByte('\n')
	}

	confirmed := false
	field := huh.NewConfirm().
		Title("Allow running lockfile commands?").
		Description(subtleStyle.Render(strings.TrimRight(b.String(), "\n"))).
		Affirmative("Allow and run").
		Negative("Cancel").
		Value(&confirmed)

	if err := runInlineField(field); err != nil {
		return false, err
	}
	return confirmed, nil
}

// SelectSkills prompts the user to select one or more discovered skills.
func SelectSkills(skills []discover.Skill) ([]discover.Skill, error) {
	if len(skills) == 0 {
		return nil, errors.New("no skills available to select")
	}

	options := make([]huh.Option[int], 0, len(skills))
	for i, s := range skills {
		options = append(options, huh.NewOption(FormatSkillLabel(s), i))
	}

	var selectedIndices []int
	field := huh.NewMultiSelect[int]().
		Title("Select skills to install").
		Description(subtleStyle.Render("Type / to filter, space to toggle, enter to confirm")).
		Filterable(true).
		Value(&selectedIndices).
		Options(options...).
		Validate(func(indices []int) error {
			if len(indices) == 0 {
				return errors.New("select at least one skill")
			}
			return nil
		})

	if err := runInlineField(field); err != nil {
		return nil, err
	}

	selected := make([]discover.Skill, 0, len(selectedIndices))
	for _, idx := range selectedIndices {
		if idx >= 0 && idx < len(skills) {
			selected = append(selected, skills[idx])
		}
	}
	return selected, nil
}

// SelectScopeAndTargets prompts for installation scope and either target names or custom paths.
func SelectScopeAndTargets(cfg *config.Config, hasProject bool) (ScopeSelection, error) {
	if cfg == nil {
		cfg = config.Default()
	}

	selectedScope := defaultScopeForPrompt(cfg.DefaultScope, hasProject)
	scopeField := huh.NewSelect[config.Scope]().
		Title("Installation scope").
		Description(subtleStyle.Render("Choose where selected skills should be installed")).
		Value(&selectedScope).
		Options(
			huh.NewOption("Global (canonical store + symlinks)", config.ScopeGlobal).
				Selected(selectedScope == config.ScopeGlobal),
			huh.NewOption("Project (direct copy + anskills.lock.json)", config.ScopeProject).
				Selected(selectedScope == config.ScopeProject),
			huh.NewOption("Custom path (direct copy to any directory)", config.ScopeCustom).
				Selected(selectedScope == config.ScopeCustom),
		)

	if err := runInlineField(scopeField); err != nil {
		return ScopeSelection{}, err
	}

	if selectedScope == config.ScopeCustom {
		var rawPaths string
		customField := huh.NewInput().
			Title("Custom destination directories").
			Description(subtleStyle.Render("Comma-separated paths (e.g. ./skills, ~/my-skills)")).
			Placeholder("/path/to/skills, ./other-skills").
			Value(&rawPaths).
			Validate(func(s string) error {
				if len(ParseCommaPaths(s)) == 0 {
					return errors.New("enter at least one destination directory")
				}
				return nil
			})

		err := runInlineField(customField)
		if err != nil {
			return ScopeSelection{}, err
		}

		return ScopeSelection{
			Scope:       config.ScopeCustom,
			CustomPaths: ParseCommaPaths(rawPaths),
			Mode:        "copy",
		}, nil
	}

	targetNames := make([]string, 0, len(cfg.Targets))
	for name := range cfg.Targets {
		targetNames = append(targetNames, name)
	}
	slices.Sort(targetNames)
	if len(targetNames) == 0 {
		return ScopeSelection{}, errors.New("no targets configured")
	}

	defaultSet := make(map[string]bool, len(cfg.DefaultTargets))
	for _, t := range cfg.DefaultTargets {
		defaultSet[t] = true
	}

	var preselected []string
	options := make([]huh.Option[string], 0, len(targetNames))
	for _, name := range targetNames {
		isDefault := defaultSet[name]
		if isDefault {
			preselected = append(preselected, name)
		}
		label := FormatTargetLabel(name, cfg.Targets[name], selectedScope)
		options = append(options, huh.NewOption(label, name).Selected(isDefault))
	}

	selectedTargets := preselected
	targetField := huh.NewMultiSelect[string]().
		Title("Target tools").
		Description(subtleStyle.Render("Select one or more target directories")).
		Value(&selectedTargets).
		Options(options...).
		Validate(func(targets []string) error {
			if len(targets) == 0 {
				return errors.New("select at least one target")
			}
			return nil
		})

	err := runInlineField(targetField)
	if err != nil {
		return ScopeSelection{}, err
	}

	mode := "symlink"
	if selectedScope == config.ScopeProject {
		mode = "copy"
	}

	return ScopeSelection{
		Scope:   selectedScope,
		Targets: selectedTargets,
		Mode:    mode,
	}, nil
}

// SelectInstalledSkills prompts the user to select installed skills by ID (or Name when ID is empty).
func SelectInstalledSkills(title string, items []InstalledItem) ([]string, error) {
	if len(items) == 0 {
		return nil, errors.New("no installed skills available")
	}
	if strings.TrimSpace(title) == "" {
		title = "Select installed skills"
	}

	options := make([]huh.Option[string], 0, len(items))
	for _, item := range items {
		val := item.ID
		if val == "" {
			val = item.Name
		}
		options = append(options, huh.NewOption(FormatInstalledLabel(item), val))
	}

	var selected []string
	field := huh.NewMultiSelect[string]().
		Title(title).
		Description(subtleStyle.Render("Type / to filter, space to toggle, enter to confirm")).
		Filterable(true).
		Value(&selected).
		Options(options...).
		Validate(func(vals []string) error {
			if len(vals) == 0 {
				return errors.New("select at least one skill")
			}
			return nil
		})

	if err := runInlineField(field); err != nil {
		return nil, err
	}
	return selected, nil
}

// PickTargetAction prompts the user to choose a target management action for selected skills.
func PickTargetAction(skillCount int) (TargetAction, error) {
	action := TargetActionSet
	desc := fmt.Sprintf("Choose how to update targets for %d selected skill(s)", skillCount)
	field := huh.NewSelect[TargetAction]().
		Title("Target action").
		Description(subtleStyle.Render(desc)).
		Value(&action).
		Options(
			huh.NewOption("Adjust targets in current scope (add / remove via checklist)", TargetActionSet),
			huh.NewOption("Add custom directory path(s)", TargetActionAddPath),
			huh.NewOption("Remove target(s) or path(s)", TargetActionRemove),
			huh.NewOption("Deploy to another scope (global / project / custom)", TargetActionDeploy),
		)

	if err := runInlineField(field); err != nil {
		return "", err
	}
	return action, nil
}

// SelectTargetChoices prompts the user to multi-select from a prepared list of target choices.
func SelectTargetChoices(title, description string, choices []TargetChoice) ([]TargetChoice, error) {
	if len(choices) == 0 {
		return nil, errors.New("no targets available to select")
	}
	if strings.TrimSpace(title) == "" {
		title = "Select targets"
	}
	if strings.TrimSpace(description) == "" {
		description = "Space to toggle, enter to confirm"
	}

	var preselected []int
	options := make([]huh.Option[int], 0, len(choices))
	for i, c := range choices {
		if c.Selected {
			preselected = append(preselected, i)
		}
		options = append(options, huh.NewOption(c.Label, i).Selected(c.Selected))
	}

	selectedIndices := preselected
	field := huh.NewMultiSelect[int]().
		Title(title).
		Description(subtleStyle.Render(description)).
		Value(&selectedIndices).
		Options(options...).
		Validate(func(indices []int) error {
			if len(indices) == 0 {
				return errors.New("select at least one target")
			}
			return nil
		})

	if err := runInlineField(field); err != nil {
		return nil, err
	}

	selected := make([]TargetChoice, 0, len(selectedIndices))
	for _, idx := range selectedIndices {
		if idx >= 0 && idx < len(choices) {
			selected = append(selected, choices[idx])
		}
	}
	return selected, nil
}

// PromptCustomPaths prompts the user for one or more comma-separated destination directories.
func PromptCustomPaths(title string) ([]string, error) {
	if strings.TrimSpace(title) == "" {
		title = "Custom destination directories"
	}
	var rawPaths string
	field := huh.NewInput().
		Title(title).
		Description(subtleStyle.Render("Comma-separated paths (e.g. ./skills, ~/my-skills)")).
		Placeholder("/path/to/skills, ./other-skills").
		Value(&rawPaths).
		Validate(func(s string) error {
			if len(ParseCommaPaths(s)) == 0 {
				return errors.New("enter at least one destination directory")
			}
			return nil
		})

	if err := runInlineField(field); err != nil {
		return nil, err
	}
	return ParseCommaPaths(rawPaths), nil
}

// PromptAutoUpdateConfig runs an inline form to configure auto-update schedule settings.
func PromptAutoUpdateConfig(current config.AutoUpdateConfig) (config.AutoUpdateConfig, error) {
	interval := strings.TrimSpace(current.Interval)
	if interval == "" {
		interval = "daily"
	}
	includeProjects := current.IncludeProjects
	backend := strings.TrimSpace(current.Backend)
	if backend == "" {
		backend = "auto"
	}

	intervalChoices := []string{"hourly", "daily", "weekly", "12h"}
	if !slices.Contains(intervalChoices, interval) {
		intervalChoices = append([]string{interval}, intervalChoices...)
	}
	intervalOpts := make([]huh.Option[string], 0, len(intervalChoices))
	for _, choice := range intervalChoices {
		intervalOpts = append(intervalOpts, huh.NewOption(choice, choice).Selected(choice == interval))
	}

	backendChoices := []string{"auto", "systemd", "launchd", "cron"}
	if !slices.Contains(backendChoices, backend) {
		backendChoices = append([]string{backend}, backendChoices...)
	}
	backendOpts := make([]huh.Option[string], 0, len(backendChoices))
	for _, choice := range backendChoices {
		backendOpts = append(backendOpts, huh.NewOption(choice, choice).Selected(choice == backend))
	}

	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("Update interval").
				Value(&interval).
				Options(intervalOpts...),
			huh.NewConfirm().
				Title("Include registered project scopes?").
				Description(subtleStyle.Render("Also update project-local installs recorded in state.json")).
				Value(&includeProjects),
			huh.NewSelect[string]().
				Title("Scheduler backend").
				Value(&backend).
				Options(backendOpts...),
		),
	).WithTheme(formTheme())

	if err := form.Run(); err != nil {
		return config.AutoUpdateConfig{}, err
	}

	return config.AutoUpdateConfig{
		Enabled:         current.Enabled,
		Interval:        interval,
		IncludeProjects: includeProjects,
		Backend:         backend,
	}, nil
}

// Confirm renders an inline yes/no confirmation prompt.
func Confirm(title, description string, defaultYes bool) (bool, error) {
	confirmed := defaultYes
	field := huh.NewConfirm().
		Title(title).
		Description(description).
		Affirmative("Yes").
		Negative("No").
		Value(&confirmed)

	if err := runInlineField(field); err != nil {
		return false, err
	}
	return confirmed, nil
}

// FormatSkillLabel formats a discovered skill for interactive selection lists.
func FormatSkillLabel(s discover.Skill) string {
	subpath := s.Subpath
	if subpath == "" {
		subpath = "."
	}

	var builder strings.Builder
	builder.WriteString(s.Name)
	if s.Plugin != "" {
		fmt.Fprintf(&builder, "  [plugin: %s]  (%s)", s.Plugin, subpath)
	} else {
		fmt.Fprintf(&builder, "  (%s)", subpath)
	}

	desc := Truncate(normalizeSingleLine(s.Description), 60)
	if desc != "" {
		builder.WriteString(" — ")
		builder.WriteString(desc)
	}
	return builder.String()
}

// FormatInstalledLabel formats an InstalledItem for interactive selection lists.
func FormatInstalledLabel(item InstalledItem) string {
	var builder strings.Builder
	name := item.Name
	if name == "" {
		name = item.ID
	}
	builder.WriteString(name)

	if item.Scope != "" {
		fmt.Fprintf(&builder, "  [%s]", item.Scope)
	}
	if item.Source != "" {
		fmt.Fprintf(&builder, "  %s", Truncate(item.Source, 40))
	}
	if item.Targets != "" {
		fmt.Fprintf(&builder, " -> %s", item.Targets)
	}
	if item.Dirty {
		builder.WriteString("  [modified]")
	}
	return builder.String()
}

// FormatTargetLabel formats a target name alongside its preview directory for the given scope.
func FormatTargetLabel(name string, target config.TargetConfig, scope config.Scope) string {
	var preview string
	switch scope {
	case config.ScopeProject:
		preview = target.ProjectDir
	case config.ScopeGlobal:
		preview = target.GlobalDir
	}
	if preview == "" {
		return name
	}
	return fmt.Sprintf("%s (%s)", name, preview)
}

// Truncate truncates s to at most max runes, appending "..." when shortened.
func Truncate(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 3 {
		return string(runes[:max])
	}
	return string(runes[:max-3]) + "..."
}

// ParseCommaPaths splits raw on commas, trims whitespace, and returns unique non-empty paths in order.
func ParseCommaPaths(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}

	seen := make(map[string]bool)
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		p := strings.TrimSpace(part)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func runInlineField(field huh.Field) error {
	return huh.NewForm(huh.NewGroup(field)).
		WithTheme(formTheme()).
		Run()
}

func defaultScopeForPrompt(configured config.Scope, hasProject bool) config.Scope {
	if !hasProject {
		return config.ScopeGlobal
	}
	switch configured {
	case config.ScopeGlobal, config.ScopeProject, config.ScopeCustom:
		return configured
	default:
		return config.ScopeGlobal
	}
}

func normalizeSingleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
