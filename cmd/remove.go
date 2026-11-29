package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type removeOptions struct {
	scope   string
	global  bool
	project bool
	targets []string
	paths   []string
	all     bool
}

func newRemoveCmd(app *appContext) *cobra.Command {
	options := &removeOptions{}

	cmd := &cobra.Command{
		Use:     "remove [names...]",
		Aliases: []string{"rm"},
		Short:   "Remove installed skills or specific targets",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRemove(cmd, app, args, options)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&options.scope, "scope", "", "limit removal to scope (global, project, custom)")
	flags.BoolVarP(&options.global, "global", "g", false, "remove global skills only")
	flags.BoolVarP(&options.project, "project", "p", false, "remove project skills only")
	flags.StringSliceVarP(&options.targets, "target", "t", nil, "remove only specified target(s)")
	flags.StringSliceVar(&options.paths, "path", nil, "remove only specified custom path(s)")
	flags.BoolVar(&options.all, "all", false, "remove all installed skills in matching scope")

	return cmd
}

func runRemove(cmd *cobra.Command, app *appContext, args []string, opts *removeOptions) error {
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

	names := slices.Clone(args)
	if len(names) == 0 {
		listScope := cmp.Or(scope, "all")
		statuses, err := app.manager.List(ctx, store.ListRequest{
			Scope:       listScope,
			ProjectRoot: projectRoot,
		})
		if err != nil {
			return err
		}

		if opts.all {
			if len(statuses) == 0 {
				if app.jsonOut {
					return writeJSON(cmd, &store.RemoveResult{Items: []store.RemoveItem{}})
				}
				fmt.Fprintln(cmd.OutOrStdout(), "No installed skills to remove.")
				return nil
			}
			for _, st := range statuses {
				if st.Record.ID != "" {
					names = append(names, st.Record.ID)
				} else {
					names = append(names, st.Record.Name)
				}
			}
		} else if interactive {
			if len(statuses) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No installed skills to remove.")
				return nil
			}
			selected, err := tui.SelectInstalledSkills("Select skills to remove", toInstalledItems(statuses))
			if err != nil {
				return err
			}
			names = selected
		} else {
			return errors.New("specify skill names to remove, or pass --all")
		}
	}

	if interactive && !app.yes {
		confirmed, err := tui.Confirm(
			fmt.Sprintf("Remove %d skill(s)?", len(names)),
			strings.Join(names, ", "),
			false,
		)
		if err != nil {
			return err
		}
		if !confirmed {
			fmt.Fprintln(cmd.OutOrStdout(), "Cancelled.")
			return nil
		}
	}

	res, err := app.manager.Remove(ctx, store.RemoveRequest{
		Names:       names,
		Scope:       scope,
		ProjectRoot: projectRoot,
		Targets:     opts.targets,
		CustomPaths: opts.paths,
	})
	if err != nil {
		return err
	}

	if app.jsonOut {
		return writeJSON(cmd, res)
	}

	out := cmd.OutOrStdout()
	if len(res.Items) == 0 {
		fmt.Fprintln(out, "No skills removed.")
		return nil
	}
	for _, item := range res.Items {
		itemScope := string(cmp.Or(item.Scope, config.ScopeProject))
		if item.RemovedFull {
			fmt.Fprintf(out, "Removed %s (%s)\n", item.Name, itemScope)
		} else {
			fmt.Fprintf(out, "Removed targets [%s] from %s (%s)\n", formatTargetsSummary(item.RemovedTargets), item.Name, itemScope)
		}
	}
	return nil
}
