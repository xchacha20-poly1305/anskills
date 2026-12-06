package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type targetRootOptions struct {
	scope   string
	global  bool
	project bool
}

type targetAddOptions struct {
	scope   string
	global  bool
	project bool
	toScope string
	targets []string
	paths   []string
	link    bool
	copy    bool
	all     bool
	force   bool
}

type targetRemoveOptions struct {
	scope   string
	global  bool
	project bool
	targets []string
	paths   []string
	all     bool
}

type targetSetOptions struct {
	scope   string
	global  bool
	project bool
	targets []string
	paths   []string
	all     bool
	force   bool
}

func newTargetCmd(app *appContext) *cobra.Command {
	options := &targetRootOptions{}

	cmd := &cobra.Command{
		Use:     "target [names...]",
		Aliases: []string{"targets"},
		Short:   "Manage target directories for installed skills",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.isInteractive(cmd) {
				return cmd.Help()
			}
			scope, err := resolveScopeFlags(options.scope, options.global, options.project)
			if err != nil {
				return err
			}
			return runTargetInteractive(cmd, app, args, scope)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&options.scope, "scope", "", "filter installed skills by scope (global, project, custom)")
	flags.BoolVarP(&options.global, "global", "g", false, "filter to global skills")
	flags.BoolVarP(&options.project, "project", "p", false, "filter to project skills")

	cmd.AddCommand(
		newTargetAddCmd(app),
		newTargetRemoveCmd(app),
		newTargetSetCmd(app),
	)
	return cmd
}

func newTargetAddCmd(app *appContext) *cobra.Command {
	options := &targetAddOptions{}

	cmd := &cobra.Command{
		Use:   "add [names...]",
		Short: "Add target directories or deploy installed skills to another scope",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTargetAdd(cmd, app, args, options)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&options.scope, "scope", "", "filter source skill by scope (global, project, custom)")
	flags.BoolVarP(&options.global, "global", "g", false, "select source skill from global scope")
	flags.BoolVarP(&options.project, "project", "p", false, "select source skill from project scope")
	flags.StringVar(&options.toScope, "to-scope", "", "deploy to a different scope (global, project, custom)")
	flags.StringSliceVarP(&options.targets, "target", "t", nil, "target tool name to add (repeatable)")
	flags.StringSliceVar(&options.paths, "path", nil, "custom destination directory path to add (repeatable)")
	flags.BoolVar(&options.link, "link", false, "use symlink mode (for cross-scope deployment)")
	flags.BoolVar(&options.copy, "copy", false, "use copy mode (for cross-scope deployment)")
	flags.BoolVar(&options.all, "all", false, "apply to all installed skills in matching scope")
	flags.BoolVarP(&options.force, "force", "f", false, "overwrite existing target files or symlinks")

	return cmd
}

func newTargetRemoveCmd(app *appContext) *cobra.Command {
	options := &targetRemoveOptions{}

	cmd := &cobra.Command{
		Use:     "remove [names...]",
		Aliases: []string{"rm"},
		Short:   "Remove target directories from installed skills",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTargetRemove(cmd, app, args, options)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&options.scope, "scope", "", "filter skill by scope (global, project, custom)")
	flags.BoolVarP(&options.global, "global", "g", false, "operate on global skills only")
	flags.BoolVarP(&options.project, "project", "p", false, "operate on project skills only")
	flags.StringSliceVarP(&options.targets, "target", "t", nil, "target tool name to remove (repeatable)")
	flags.StringSliceVar(&options.paths, "path", nil, "custom destination directory path to remove (repeatable)")
	flags.BoolVar(&options.all, "all", false, "apply to all installed skills in matching scope")

	return cmd
}

func newTargetSetCmd(app *appContext) *cobra.Command {
	options := &targetSetOptions{}

	cmd := &cobra.Command{
		Use:   "set [names...]",
		Short: "Replace the target directories of installed skills with an exact set",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTargetSet(cmd, app, args, options)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&options.scope, "scope", "", "filter skill by scope (global, project, custom)")
	flags.BoolVarP(&options.global, "global", "g", false, "operate on global skills only")
	flags.BoolVarP(&options.project, "project", "p", false, "operate on project skills only")
	flags.StringSliceVarP(&options.targets, "target", "t", nil, "target tool name to keep (repeatable)")
	flags.StringSliceVar(&options.paths, "path", nil, "custom destination directory path to keep (repeatable)")
	flags.BoolVar(&options.all, "all", false, "apply to all installed skills in matching scope")
	flags.BoolVarP(&options.force, "force", "f", false, "overwrite existing target files or symlinks")

	return cmd
}

func runTargetAdd(cmd *cobra.Command, app *appContext, args []string, opts *targetAddOptions) error {
	ctx := cmd.Context()
	interactive := app.isInteractive(cmd)

	if opts.link && opts.copy {
		return errors.New("--link and --copy are mutually exclusive")
	}

	scope, err := resolveScopeFlags(opts.scope, opts.global, opts.project)
	if err != nil {
		return err
	}

	toScope, err := parseOptionalScope(opts.toScope)
	if err != nil {
		return fmt.Errorf("--to-scope: %w", err)
	}

	projectRoot, err := resolveTargetProjectRoot(scope, toScope)
	if err != nil {
		return err
	}

	names, err := resolveTargetSkillNames(cmd, app, interactive, args, scope, projectRoot, opts.all, "Select skills to add targets to")
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return nil
	}

	targets := slices.Clone(opts.targets)
	paths := slices.Clone(opts.paths)
	if len(targets) == 0 && len(paths) == 0 {
		if !interactive {
			return errors.New("specify at least one --target or --path")
		}
		_, hasProject, _, err := detectProjectRoot()
		if err != nil {
			return err
		}
		sel, err := tui.SelectScopeAndTargets(app.config, hasProject)
		if err != nil {
			return err
		}
		if toScope == "" {
			toScope = sel.Scope
		}
		targets = sel.Targets
		paths = sel.CustomPaths
		if toScope == config.ScopeProject && projectRoot == "" {
			projectRoot, err = resolveTargetProjectRoot(scope, toScope)
			if err != nil {
				return err
			}
		}
	}

	var mode store.InstallMode
	switch {
	case opts.link:
		mode = store.ModeLink
	case opts.copy:
		mode = store.ModeCopy
	}

	req := store.TargetAddRequest{
		Names:       names,
		Scope:       scope,
		ToScope:     toScope,
		ProjectRoot: projectRoot,
		Targets:     targets,
		CustomPaths: paths,
		Mode:        mode,
		Force:       opts.force,
	}

	res, err := app.manager.AddTargets(ctx, req)
	if err != nil {
		if resolvedNames, handled, resolveErr := maybeDisambiguateInteractive(interactive, req.Names, err); handled {
			if resolveErr != nil {
				return resolveErr
			}
			req.Names = resolvedNames
			res, err = app.manager.AddTargets(ctx, req)
		}
	}
	if err != nil {
		return err
	}

	return printTargetManageResult(cmd, app.jsonOut, res)
}

func runTargetRemove(cmd *cobra.Command, app *appContext, args []string, opts *targetRemoveOptions) error {
	ctx := cmd.Context()
	interactive := app.isInteractive(cmd)

	scope, err := resolveScopeFlags(opts.scope, opts.global, opts.project)
	if err != nil {
		return err
	}

	projectRoot, _, err := resolveListOrLockRoot(scope)
	if err != nil {
		return err
	}

	names, err := resolveTargetSkillNames(cmd, app, interactive, args, scope, projectRoot, opts.all, "Select skills to remove targets from")
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return nil
	}

	targets := slices.Clone(opts.targets)
	paths := slices.Clone(opts.paths)
	if len(targets) == 0 && len(paths) == 0 {
		if !interactive {
			return errors.New("specify at least one --target or --path to remove")
		}
		statuses, err := app.manager.List(ctx, store.ListRequest{
			Scope:       cmp.Or(scope, "all"),
			ProjectRoot: projectRoot,
		})
		if err != nil {
			return err
		}
		choices := buildExistingTargetChoices(filterStatusesByIDs(statuses, names))
		if len(choices) == 0 {
			return errors.New("no targets found on selected skills")
		}
		picked, err := tui.SelectTargetChoices("Select targets to remove", "Space to toggle, enter to confirm", choices)
		if err != nil {
			return err
		}
		targets, paths = splitTargetChoices(picked)
	}

	req := store.TargetRemoveRequest{
		Names:       names,
		Scope:       scope,
		ProjectRoot: projectRoot,
		Targets:     targets,
		CustomPaths: paths,
	}

	res, err := app.manager.RemoveTargets(ctx, req)
	if err != nil {
		if resolvedNames, handled, resolveErr := maybeDisambiguateInteractive(interactive, req.Names, err); handled {
			if resolveErr != nil {
				return resolveErr
			}
			req.Names = resolvedNames
			res, err = app.manager.RemoveTargets(ctx, req)
		}
	}
	if err != nil {
		return err
	}

	return printTargetManageResult(cmd, app.jsonOut, res)
}

func runTargetSet(cmd *cobra.Command, app *appContext, args []string, opts *targetSetOptions) error {
	ctx := cmd.Context()
	interactive := app.isInteractive(cmd)

	scope, err := resolveScopeFlags(opts.scope, opts.global, opts.project)
	if err != nil {
		return err
	}

	projectRoot, _, err := resolveListOrLockRoot(scope)
	if err != nil {
		return err
	}

	names, err := resolveTargetSkillNames(cmd, app, interactive, args, scope, projectRoot, opts.all, "Select skills to set targets for")
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return nil
	}

	targets := slices.Clone(opts.targets)
	paths := slices.Clone(opts.paths)
	if len(targets) == 0 && len(paths) == 0 {
		if !interactive {
			return errors.New("specify at least one --target or --path")
		}
		statuses, err := app.manager.List(ctx, store.ListRequest{
			Scope:       cmp.Or(scope, "all"),
			ProjectRoot: projectRoot,
		})
		if err != nil {
			return err
		}
		selectedStatuses := filterStatusesByIDs(statuses, names)
		choices := buildSetTargetChoices(app.config, selectedStatuses)
		picked, err := tui.SelectTargetChoices("Select targets to keep", "Checked targets will be kept or added; unchecked targets will be removed", choices)
		if err != nil {
			return err
		}
		targets, paths = splitTargetChoices(picked)
	}

	req := store.TargetSetRequest{
		Names:       names,
		Scope:       scope,
		ProjectRoot: projectRoot,
		Targets:     targets,
		CustomPaths: paths,
		Force:       opts.force,
	}

	res, err := app.manager.SetTargets(ctx, req)
	if err != nil {
		if resolvedNames, handled, resolveErr := maybeDisambiguateInteractive(interactive, req.Names, err); handled {
			if resolveErr != nil {
				return resolveErr
			}
			req.Names = resolvedNames
			res, err = app.manager.SetTargets(ctx, req)
		}
	}
	if err != nil {
		return err
	}

	return printTargetManageResult(cmd, app.jsonOut, res)
}

func runTargetInteractive(cmd *cobra.Command, app *appContext, args []string, scope config.Scope) error {
	ctx := cmd.Context()

	projectRoot, hasProject, cwd, err := detectProjectRoot()
	if err != nil {
		return err
	}
	listProjectRoot := ""
	if hasProject {
		listProjectRoot = projectRoot
	} else if scope == config.ScopeProject {
		listProjectRoot = cwd
	}

	statuses, err := app.manager.List(ctx, store.ListRequest{
		Scope:       cmp.Or(scope, "all"),
		ProjectRoot: listProjectRoot,
	})
	if err != nil {
		return err
	}
	if len(statuses) == 0 {
		fmt.Fprintln(cmd.OutOrStdout(), "No installed skills found.")
		return nil
	}

	selectedIDs := slices.Clone(args)
	if len(selectedIDs) == 0 {
		selectedIDs, err = tui.SelectInstalledSkills("Select skills to manage targets", toTargetInstalledItems(statuses))
		if err != nil {
			return err
		}
	}

	selectedStatuses := filterStatusesByIDs(statuses, selectedIDs)
	action, err := tui.PickTargetAction(len(selectedIDs))
	if err != nil {
		return err
	}

	switch action {
	case tui.TargetActionSet:
		choices := buildSetTargetChoices(app.config, selectedStatuses)
		picked, err := tui.SelectTargetChoices(
			"Adjust targets in current scope",
			"Checked targets will be kept or added; unchecked targets will be removed",
			choices,
		)
		if err != nil {
			return err
		}
		targets, paths := splitTargetChoices(picked)
		res, err := app.manager.SetTargets(ctx, store.TargetSetRequest{
			Names:       selectedIDs,
			Scope:       scope,
			ProjectRoot: listProjectRoot,
			Targets:     targets,
			CustomPaths: paths,
		})
		if err != nil {
			return err
		}
		return printTargetManageResult(cmd, app.jsonOut, res)

	case tui.TargetActionAddPath:
		paths, err := tui.PromptCustomPaths("Custom destination directories to add")
		if err != nil {
			return err
		}
		res, err := app.manager.AddTargets(ctx, store.TargetAddRequest{
			Names:       selectedIDs,
			Scope:       scope,
			ProjectRoot: listProjectRoot,
			CustomPaths: paths,
		})
		if err != nil {
			return err
		}
		return printTargetManageResult(cmd, app.jsonOut, res)

	case tui.TargetActionRemove:
		choices := buildExistingTargetChoices(selectedStatuses)
		if len(choices) == 0 {
			return errors.New("no targets found on selected skills")
		}
		picked, err := tui.SelectTargetChoices("Select targets or paths to remove", "Space to toggle, enter to confirm", choices)
		if err != nil {
			return err
		}
		targets, paths := splitTargetChoices(picked)
		res, err := app.manager.RemoveTargets(ctx, store.TargetRemoveRequest{
			Names:       selectedIDs,
			Scope:       scope,
			ProjectRoot: listProjectRoot,
			Targets:     targets,
			CustomPaths: paths,
		})
		if err != nil {
			return err
		}
		return printTargetManageResult(cmd, app.jsonOut, res)

	case tui.TargetActionDeploy:
		sel, err := tui.SelectScopeAndTargets(app.config, hasProject)
		if err != nil {
			return err
		}
		deployProjectRoot := listProjectRoot
		if sel.Scope == config.ScopeProject {
			if hasProject {
				deployProjectRoot = projectRoot
			} else {
				deployProjectRoot = cwd
			}
		}
		res, err := app.manager.AddTargets(ctx, store.TargetAddRequest{
			Names:       selectedIDs,
			Scope:       scope,
			ToScope:     sel.Scope,
			ProjectRoot: deployProjectRoot,
			Targets:     sel.Targets,
			CustomPaths: sel.CustomPaths,
			Mode:        modeFromPrompt(sel.Mode),
		})
		if err != nil {
			return err
		}
		return printTargetManageResult(cmd, app.jsonOut, res)

	default:
		return nil
	}
}

func resolveTargetSkillNames(
	cmd *cobra.Command,
	app *appContext,
	interactive bool,
	args []string,
	scope config.Scope,
	projectRoot string,
	allFlag bool,
	promptTitle string,
) ([]string, error) {
	if len(args) > 0 {
		return slices.Clone(args), nil
	}

	statuses, err := app.manager.List(cmd.Context(), store.ListRequest{
		Scope:       cmp.Or(scope, "all"),
		ProjectRoot: projectRoot,
	})
	if err != nil {
		return nil, err
	}

	if allFlag {
		if len(statuses) == 0 {
			if app.jsonOut {
				return nil, writeJSON(cmd, &store.TargetManageResult{Items: []store.TargetManageItem{}})
			}
			fmt.Fprintln(cmd.OutOrStdout(), "No installed skills found.")
			return nil, nil
		}
		names := make([]string, 0, len(statuses))
		for _, st := range statuses {
			names = append(names, statusIdentifier(st.Record))
		}
		return names, nil
	}

	if interactive {
		if len(statuses) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "No installed skills found.")
			return nil, nil
		}
		return tui.SelectInstalledSkills(promptTitle, toTargetInstalledItems(statuses))
	}

	return nil, errors.New("specify skill names, or pass --all")
}

func maybeDisambiguateInteractive(interactive bool, names []string, err error) ([]string, bool, error) {
	if !interactive {
		return nil, false, nil
	}
	ambErr, ok := errors.AsType[*store.AmbiguousSkillError](err)
	if !ok {
		return nil, false, nil
	}

	statuses := make([]store.SkillStatus, 0, len(ambErr.Matches))
	for _, rec := range ambErr.Matches {
		statuses = append(statuses, store.SkillStatus{Record: rec})
	}
	picked, pickErr := tui.SelectInstalledSkills(
		fmt.Sprintf("Multiple records match %q — select which to update", ambErr.Name),
		toTargetInstalledItems(statuses),
	)
	if pickErr != nil {
		return nil, true, pickErr
	}

	replaced := make([]string, 0, len(names)-1+len(picked))
	for _, n := range names {
		if n == ambErr.Name {
			replaced = append(replaced, picked...)
		} else {
			replaced = append(replaced, n)
		}
	}
	return replaced, true, nil
}

func resolveTargetProjectRoot(scope, toScope config.Scope) (string, error) {
	root, hasProject, cwd, err := detectProjectRoot()
	if err != nil {
		return "", err
	}
	if hasProject {
		return root, nil
	}
	if scope == config.ScopeProject || toScope == config.ScopeProject {
		return cwd, nil
	}
	return "", nil
}

func parseOptionalScope(raw string) (config.Scope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	parsed := config.Scope(trimmed)
	switch parsed {
	case config.ScopeGlobal, config.ScopeProject, config.ScopeCustom:
		return parsed, nil
	default:
		return "", fmt.Errorf("invalid scope %q (expected global, project, or custom)", raw)
	}
}

func statusIdentifier(rec store.SkillRecord) string {
	if rec.ID != "" {
		return rec.ID
	}
	return string(cmp.Or(rec.Scope, config.ScopeProject)) + ":" + rec.Name
}

func toTargetInstalledItems(statuses []store.SkillStatus) []tui.InstalledItem {
	items := toInstalledItems(statuses)
	for i := range items {
		if items[i].ID == "" {
			items[i].ID = statusIdentifier(statuses[i].Record)
		}
	}
	return items
}

func filterStatusesByIDs(statuses []store.SkillStatus, ids []string) []store.SkillStatus {
	idSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		idSet[id] = true
	}
	var out []store.SkillStatus
	for _, st := range statuses {
		if idSet[statusIdentifier(st.Record)] || idSet[st.Record.ID] || idSet[st.Record.Name] {
			out = append(out, st)
		}
	}
	return out
}

func buildSetTargetChoices(cfg *config.Config, selected []store.SkillStatus) []tui.TargetChoice {
	if cfg == nil {
		cfg = config.Default()
	}

	allCustomScope := len(selected) > 0
	var uniformScope config.Scope
	for i, st := range selected {
		sc := cmp.Or(st.Record.Scope, config.ScopeProject)
		if sc != config.ScopeCustom {
			allCustomScope = false
		}
		if i == 0 {
			uniformScope = sc
		} else if uniformScope != sc {
			uniformScope = ""
		}
	}

	// Count how many selected skills currently have each named target or custom base dir.
	targetCounts := make(map[string]int)
	customCounts := make(map[string]int)
	var customOrder []string
	for _, st := range selected {
		seenTarget := make(map[string]bool)
		seenCustom := make(map[string]bool)
		for _, t := range st.Record.Targets {
			if t.Target == "custom" {
				baseDir := customTargetBaseDir(t.Path, st.ProjectRoot)
				if !seenCustom[baseDir] {
					seenCustom[baseDir] = true
					if customCounts[baseDir] == 0 {
						customOrder = append(customOrder, baseDir)
					}
					customCounts[baseDir]++
				}
			} else if !seenTarget[t.Target] {
				seenTarget[t.Target] = true
				targetCounts[t.Target]++
			}
		}
	}

	var choices []tui.TargetChoice
	if !allCustomScope {
		names := make([]string, 0, len(cfg.Targets))
		for name := range cfg.Targets {
			names = append(names, name)
		}
		slices.Sort(names)

		for _, name := range names {
			label := name
			if uniformScope == config.ScopeGlobal || uniformScope == config.ScopeProject {
				label = tui.FormatTargetLabel(name, cfg.Targets[name], uniformScope)
			}
			preselect := len(selected) > 0 && targetCounts[name] == len(selected)
			choices = append(choices, tui.TargetChoice{
				Label:    label,
				Value:    name,
				IsCustom: false,
				Selected: preselect,
			})
		}
	}

	slices.Sort(customOrder)
	for _, baseDir := range customOrder {
		preselect := len(selected) > 0 && customCounts[baseDir] == len(selected)
		choices = append(choices, tui.TargetChoice{
			Label:    fmt.Sprintf("custom (%s)", baseDir),
			Value:    baseDir,
			IsCustom: true,
			Selected: preselect,
		})
	}

	return choices
}

func buildExistingTargetChoices(selected []store.SkillStatus) []tui.TargetChoice {
	seenTarget := make(map[string]bool)
	seenCustom := make(map[string]bool)
	var targetNames []string
	var customDirs []string

	for _, st := range selected {
		for _, t := range st.Record.Targets {
			if t.Target == "custom" {
				baseDir := customTargetBaseDir(t.Path, st.ProjectRoot)
				if !seenCustom[baseDir] {
					seenCustom[baseDir] = true
					customDirs = append(customDirs, baseDir)
				}
			} else if !seenTarget[t.Target] {
				seenTarget[t.Target] = true
				targetNames = append(targetNames, t.Target)
			}
		}
	}

	slices.Sort(targetNames)
	slices.Sort(customDirs)

	choices := make([]tui.TargetChoice, 0, len(targetNames)+len(customDirs))
	for _, name := range targetNames {
		choices = append(choices, tui.TargetChoice{
			Label: name,
			Value: name,
		})
	}
	for _, dir := range customDirs {
		choices = append(choices, tui.TargetChoice{
			Label:    fmt.Sprintf("custom (%s)", dir),
			Value:    dir,
			IsCustom: true,
		})
	}
	return choices
}

func splitTargetChoices(choices []tui.TargetChoice) (targets, customPaths []string) {
	for _, c := range choices {
		if c.IsCustom {
			customPaths = append(customPaths, c.Value)
		} else {
			targets = append(targets, c.Value)
		}
	}
	return targets, customPaths
}

func customTargetBaseDir(recordPath, projectRoot string) string {
	p := filepath.FromSlash(recordPath)
	if !filepath.IsAbs(p) && projectRoot != "" {
		p = filepath.Join(projectRoot, p)
	}
	return filepath.Dir(filepath.Clean(p))
}

func printTargetManageResult(cmd *cobra.Command, jsonOut bool, res *store.TargetManageResult) error {
	if jsonOut {
		return writeJSON(cmd, res)
	}
	out := cmd.OutOrStdout()
	if len(res.Items) == 0 {
		fmt.Fprintln(out, "No target changes.")
		return nil
	}
	for _, item := range res.Items {
		scopeLabel := string(cmp.Or(item.Scope, config.ScopeProject))
		if item.SourceScope != "" && item.SourceScope != item.Scope {
			scopeLabel = fmt.Sprintf("%s -> %s", item.SourceScope, scopeLabel)
		}

		var parts []string
		if len(item.AddedTargets) > 0 {
			parts = append(parts, "+"+formatTargetsSummary(item.AddedTargets))
		}
		if len(item.RemovedTargets) > 0 {
			parts = append(parts, "-"+formatTargetsSummary(item.RemovedTargets))
		}
		if len(parts) == 0 {
			fmt.Fprintf(out, "  - %s (%s): unchanged -> %s\n", item.Name, scopeLabel, formatTargetsSummary(item.Targets))
		} else {
			fmt.Fprintf(out, "  - %s (%s): %s -> %s\n", item.Name, scopeLabel, strings.Join(parts, ", "), formatTargetsSummary(item.Targets))
		}
	}
	return nil
}
