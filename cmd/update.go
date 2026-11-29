package cmd

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type updateOptions struct {
	scope       string
	global      bool
	project     bool
	all         bool
	allProjects bool
	ref         string
	force       bool
	dryRun      bool
}

func newUpdateCmd(app *appContext) *cobra.Command {
	options := &updateOptions{}

	command := &cobra.Command{
		Use:   "update [names...]",
		Short: "Check for and apply updates to installed skills",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUpdate(cmd, app, args, options)
		},
	}

	flags := command.Flags()
	flags.StringVar(&options.scope, "scope", "", "limit updates to scope (global, project, custom)")
	flags.BoolVarP(&options.global, "global", "g", false, "update global skills only")
	flags.BoolVarP(&options.project, "project", "p", false, "update current project skills only")
	flags.BoolVar(&options.all, "all", false, "update all matching skills without prompting")
	flags.BoolVar(&options.allProjects, "all-projects", false, "include all registered project roots")
	flags.StringVar(&options.ref, "ref", "", "override branch, tag, or commit ref")
	flags.BoolVarP(&options.force, "force", "f", false, "overwrite dirty or pinned skills")
	flags.BoolVar(&options.dryRun, "dry-run", false, "check for updates without modifying files")

	return command
}

func runUpdate(cmd *cobra.Command, app *appContext, args []string, opts *updateOptions) error {
	ctx := cmd.Context()
	scope, err := resolveScopeFlags(opts.scope, opts.global, opts.project)
	if err != nil {
		return err
	}

	projectRoot, _, err := resolveListOrLockRoot(scope)
	if err != nil {
		return err
	}

	names := slices.Clone(args)
	if len(names) == 0 && app.isInteractive(cmd) && !opts.all && app.forceTUI {
		listScope := scope
		if listScope == "" {
			listScope = "all"
		}
		statuses, err := app.manager.List(ctx, store.ListRequest{
			Scope:       listScope,
			ProjectRoot: projectRoot,
			CheckDirty:  true,
		})
		if err != nil {
			return err
		}
		if len(statuses) > 0 {
			selected, err := tui.SelectInstalledSkills("Select skills to update", toInstalledItems(statuses))
			if err != nil {
				return err
			}
			names = selected
		}
	}

	updateResult, err := app.manager.Update(ctx, store.UpdateRequest{
		Names:       names,
		Scope:       scope,
		ProjectRoot: projectRoot,
		AllProjects: opts.allProjects,
		RefOverride: opts.ref,
		Force:       opts.force,
		DryRun:      opts.dryRun,
	})
	if err != nil {
		return err
	}

	if app.jsonOut {
		return writeJSON(cmd, updateResult)
	}

	out := cmd.OutOrStdout()
	if len(updateResult.Items) == 0 {
		fmt.Fprintln(out, "No matching skills to update.")
		return nil
	}

	for _, item := range updateResult.Items {
		scopeLabel := string(cmp.Or(item.Scope, config.ScopeProject))
		fmt.Fprintf(out, "%s (%s): %s\n", item.Name, scopeLabel, formatUpdateStatus(item.Status))
	}
	return nil
}

func formatUpdateStatus(status store.UpdateStatus) string {
	switch status {
	case store.StatusUpdated:
		return "updated"
	case store.StatusUpToDate:
		return "up-to-date"
	case store.StatusUpdateAvailable:
		return "update-available"
	case store.StatusDirty:
		return "dirty (skipped)"
	case store.StatusPinned:
		return "pinned (skipped)"
	case store.StatusSkippedBuiltin:
		return "builtin (skipped)"
	default:
		return string(status)
	}
}
