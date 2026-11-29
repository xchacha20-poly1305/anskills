package cmd

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/discover"
	"github.com/xchacha20-poly1305/anskills/source"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type addOptions struct {
	provider   string
	ref        string
	skills     []string
	plugins    []string
	subpaths   []string
	renameAs   string
	scope      string
	global     bool
	project    bool
	targets    []string
	paths      []string
	link       bool
	copy       bool
	includeAll bool
	listOnly   bool
	force      bool
}

type discoverListOutput struct {
	Source   string           `json:"source"`
	Provider string           `json:"provider"`
	Repo     string           `json:"repo"`
	Ref      string           `json:"ref,omitempty"`
	Commit   string           `json:"commit,omitempty"`
	Skills   []discover.Skill `json:"skills"`
}

type installDestination struct {
	scope       config.Scope
	projectRoot string
	targets     []string
	customPaths []string
	mode        store.InstallMode
}

func newAddCmd(app *appContext) *cobra.Command {
	options := &addOptions{}

	command := &cobra.Command{
		Use:   "add [source]",
		Short: "Discover and install skills from a Git repository or local path",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runAdd(cmd, app, args, options)
		},
	}

	f := command.Flags()
	f.StringVar(&options.provider, "provider", "", "override git hosting provider")
	f.StringVar(&options.ref, "ref", "", "branch, tag, or commit ref")
	f.StringSliceVar(&options.skills, "skill", nil, "skill name to install (repeatable)")
	f.StringSliceVar(&options.plugins, "plugin", nil, "plugin group to install (repeatable)")
	f.StringSliceVar(&options.subpaths, "subpath", nil, "skill subpath to install (repeatable)")
	f.StringVar(&options.renameAs, "as", "", "install a single skill under a different name")
	f.StringVar(&options.scope, "scope", "", "install scope (global, project, custom)")
	f.BoolVarP(&options.global, "global", "g", false, "install globally")
	f.BoolVarP(&options.project, "project", "p", false, "install into current project")
	f.StringSliceVarP(&options.targets, "target", "t", nil, "target tool name (repeatable)")
	f.StringSliceVar(&options.paths, "path", nil, "custom install directory path (repeatable)")
	f.BoolVar(&options.link, "link", false, "symlink targets from canonical store")
	f.BoolVar(&options.copy, "copy", false, "copy skill files directly into targets")
	f.BoolVar(&options.includeAll, "all", false, "include template, test, and example directories during discovery")
	f.BoolVar(&options.listOnly, "list", false, "discover and list available skills without installing")
	f.BoolVarP(&options.force, "force", "f", false, "overwrite existing target files or symlinks")

	return command
}

func runAdd(cmd *cobra.Command, app *appContext, args []string, opts *addOptions) error {
	ctx := cmd.Context()
	interactive := app.isInteractive(cmd)

	rawSource := ""
	if len(args) > 0 {
		rawSource = args[0]
	} else if interactive {
		var err error
		rawSource, err = tui.PromptSource(app.config.DefaultProvider)
		if err != nil {
			return err
		}
	} else {
		return errors.New("missing required source argument")
	}

	parseOptions := source.ParseOptions{
		DefaultProvider:  app.config.DefaultProvider,
		ExplicitProvider: opts.provider,
		Protocol:         app.config.GitProtocol,
		Ref:              opts.ref,
		Providers:        app.manager.ProvidersMap(),
	}

	if opts.listOnly {
		discoverOpts := discover.Options{IncludeAll: opts.includeAll}
		if len(opts.subpaths) == 1 {
			discoverOpts.Subpath = opts.subpaths[0]
		}
		discoverResult, err := app.manager.Discover(ctx, rawSource, parseOptions, discoverOpts)
		if err != nil {
			return err
		}
		skills := discoverResult.Skills
		if len(opts.skills) > 0 || len(opts.plugins) > 0 || len(opts.subpaths) > 0 {
			skills, err = discover.Select(skills, discover.Filter{
				Skills:   opts.skills,
				Plugins:  opts.plugins,
				Subpaths: opts.subpaths,
			})
			if err != nil {
				return err
			}
		}
		return printDiscoveredSkills(cmd, app.jsonOut, rawSource, discoverResult, skills)
	}

	// Validate scope and mode flags before performing remote Git work.
	_, err := resolveScopeFlags(opts.scope, opts.global, opts.project)
	if err != nil {
		return err
	}
	if opts.link && opts.copy {
		return errors.New("--link and --copy are mutually exclusive")
	}
	_, err = source.Parse(rawSource, parseOptions)
	if err != nil {
		return err
	}

	skillsFilter := slices.Clone(opts.skills)
	pluginsFilter := slices.Clone(opts.plugins)
	subpathsFilter := slices.Clone(opts.subpaths)

	hasExplicitFilter := len(skillsFilter) > 0 || len(pluginsFilter) > 0 || len(subpathsFilter) > 0
	if !hasExplicitFilter {
		discoverResult, err := app.manager.Discover(ctx, rawSource, parseOptions, discover.Options{
			IncludeAll: opts.includeAll,
		})
		if err != nil {
			return err
		}
		if len(discoverResult.Skills) == 0 {
			return fmt.Errorf("no skills found in %s", rawSource)
		}

		if interactive {
			if len(discoverResult.Skills) > 1 || app.forceTUI {
				selected, err := tui.SelectSkills(discoverResult.Skills)
				if err != nil {
					return err
				}
				subpathsFilter = skillSubpaths(selected)
			} else {
				subpathsFilter = skillSubpaths(discoverResult.Skills)
			}
		} else {
			if len(discoverResult.Skills) == 1 || app.yes || opts.includeAll {
				subpathsFilter = skillSubpaths(discoverResult.Skills)
			} else {
				return fmt.Errorf(
					"multiple skills found in %s (%s); specify --skill, --plugin, --subpath, or --all -y",
					rawSource,
					formatAvailableSkillNames(discoverResult.Skills),
				)
			}
		}
	}

	destination, err := resolveInstallDestination(
		app,
		interactive,
		opts.scope,
		opts.global,
		opts.project,
		opts.targets,
		opts.paths,
		opts.link,
		opts.copy,
	)
	if err != nil {
		return err
	}

	installResult, err := app.manager.Install(ctx, store.InstallRequest{
		RawSource:   rawSource,
		Provider:    opts.provider,
		Ref:         opts.ref,
		Skills:      skillsFilter,
		Plugins:     pluginsFilter,
		Subpaths:    subpathsFilter,
		IncludeAll:  opts.includeAll,
		RenameAs:    opts.renameAs,
		Scope:       destination.scope,
		ProjectRoot: destination.projectRoot,
		Targets:     destination.targets,
		CustomPaths: destination.customPaths,
		Mode:        destination.mode,
		Force:       opts.force,
	})
	if err != nil {
		return err
	}

	return printInstallResult(cmd, app.jsonOut, installResult)
}

func resolveInstallDestination(
	app *appContext,
	interactive bool,
	rawScope string,
	globalFlag bool,
	projectFlag bool,
	targets []string,
	customPaths []string,
	linkFlag bool,
	copyFlag bool,
) (installDestination, error) {
	if linkFlag && copyFlag {
		return installDestination{}, errors.New("--link and --copy are mutually exclusive")
	}

	scope, err := resolveScopeFlags(rawScope, globalFlag, projectFlag)
	if err != nil {
		return installDestination{}, err
	}
	if len(customPaths) > 0 && scope == "" {
		scope = config.ScopeCustom
	}

	scopeSpecified := scope != ""
	destSpecified := len(targets) > 0 || len(customPaths) > 0

	projectRoot, hasProject, cwd, err := detectProjectRoot()
	if err != nil {
		return installDestination{}, err
	}

	resolvedTargets := slices.Clone(targets)
	resolvedCustomPaths := slices.Clone(customPaths)
	var mode store.InstallMode
	switch {
	case linkFlag:
		mode = store.ModeLink
	case copyFlag:
		mode = store.ModeCopy
	}

	if !scopeSpecified && !destSpecified {
		if interactive {
			sel, err := tui.SelectScopeAndTargets(app.config, hasProject)
			if err != nil {
				return installDestination{}, err
			}
			scope = sel.Scope
			resolvedTargets = sel.Targets
			resolvedCustomPaths = sel.CustomPaths
			if mode == "" {
				mode = modeFromPrompt(sel.Mode)
			}
		} else {
			scope = app.config.DefaultScope
			if scope == "" {
				scope = config.ScopeGlobal
			}
			resolvedTargets = slices.Clone(app.config.DefaultTargets)
		}
	} else if scopeSpecified && !destSpecified && scope != config.ScopeCustom {
		if interactive && app.forceTUI {
			sel, err := tui.SelectScopeAndTargets(app.config, hasProject)
			if err != nil {
				return installDestination{}, err
			}
			scope = sel.Scope
			resolvedTargets = sel.Targets
			resolvedCustomPaths = sel.CustomPaths
			if mode == "" {
				mode = modeFromPrompt(sel.Mode)
			}
		} else {
			resolvedTargets = slices.Clone(app.config.DefaultTargets)
		}
	} else if !scopeSpecified && destSpecified {
		scope = app.config.DefaultScope
		if scope == "" {
			scope = config.ScopeGlobal
		}
	}

	var effectiveProjectRoot string
	if scope == config.ScopeProject {
		if hasProject {
			effectiveProjectRoot = projectRoot
		} else if scopeSpecified || interactive {
			effectiveProjectRoot = cwd
		} else {
			return installDestination{}, errors.New("project scope requires a project root (no .git or anskills.lock.json found)")
		}
	}

	return installDestination{
		scope:       scope,
		projectRoot: effectiveProjectRoot,
		targets:     resolvedTargets,
		customPaths: resolvedCustomPaths,
		mode:        mode,
	}, nil
}

func modeFromPrompt(m string) store.InstallMode {
	switch m {
	case "symlink", string(store.ModeLink):
		return store.ModeLink
	case string(store.ModeCopy):
		return store.ModeCopy
	default:
		return ""
	}
}

func skillSubpaths(skills []discover.Skill) []string {
	subpaths := make([]string, 0, len(skills))
	for _, skill := range skills {
		subpaths = append(subpaths, skill.Subpath)
	}
	return subpaths
}

func formatAvailableSkillNames(skills []discover.Skill) string {
	names := make([]string, 0, len(skills))
	for _, skill := range skills {
		names = append(names, skill.Name)
	}
	return strings.Join(names, ", ")
}

func printDiscoveredSkills(cmd *cobra.Command, jsonOut bool, rawSource string, res *store.DiscoverResult, skills []discover.Skill) error {
	if skills == nil {
		skills = []discover.Skill{}
	}
	if jsonOut {
		return writeJSON(cmd, discoverListOutput{
			Source:   rawSource,
			Provider: res.Spec.Provider,
			Repo:     res.Spec.Repo,
			Ref:      res.ResolvedRef,
			Commit:   res.HeadCommit,
			Skills:   skills,
		})
	}

	out := cmd.OutOrStdout()
	if len(skills) == 0 {
		fmt.Fprintln(out, "No skills found.")
		return nil
	}

	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tPLUGIN\tSUBPATH\tDESCRIPTION")
	for _, skill := range skills {
		plugin := skill.Plugin
		if plugin == "" {
			plugin = "-"
		}
		subpath := skill.Subpath
		if subpath == "" {
			subpath = "."
		}
		desc := tui.Truncate(strings.Join(strings.Fields(skill.Description), " "), 60)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", skill.Name, plugin, subpath, desc)
	}
	return w.Flush()
}

func printInstallResult(cmd *cobra.Command, jsonOut bool, res *store.InstallResult) error {
	if jsonOut {
		return writeJSON(cmd, res)
	}
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Installed %d skill(s):\n", len(res.Skills))
	for _, skill := range res.Skills {
		scope := string(skill.Scope)
		if scope == "" {
			scope = string(config.ScopeProject)
		}
		fmt.Fprintf(out, "  - %s (%s, %s) -> %s\n", skill.Name, scope, skill.Mode, formatTargetsSummary(skill.Targets))
	}
	return nil
}
