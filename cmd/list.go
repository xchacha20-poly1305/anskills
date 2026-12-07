package cmd

import (
	"cmp"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type listOptions struct {
	scope      string
	checkDirty bool
}

func newListCmd(app *appContext) *cobra.Command {
	opts := &listOptions{scope: "all"}

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List installed skills",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runList(cmd, app, opts)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&opts.scope, "scope", "all", "filter by scope (all, global, project, custom)")
	flags.BoolVar(&opts.checkDirty, "check-dirty", false, "verify on-disk hashes and presence")

	return cmd
}

func runList(cmd *cobra.Command, app *appContext, opts *listOptions) error {
	scope := cmp.Or(config.Scope(strings.TrimSpace(opts.scope)), "all")

	projectRoot, _, err := resolveListOrLockRoot(scope)
	if err != nil {
		return err
	}

	statuses, err := app.manager.List(cmd.Context(), store.ListRequest{
		Scope:       scope,
		ProjectRoot: projectRoot,
		CheckDirty:  opts.checkDirty,
	})
	if err != nil {
		return err
	}
	if statuses == nil {
		statuses = []store.SkillStatus{}
	}

	if app.jsonOut {
		return writeJSON(cmd, statuses)
	}

	out := cmd.OutOrStdout()
	if len(statuses) == 0 {
		fmt.Fprintln(out, "No skills installed.")
		return nil
	}

	writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if opts.checkDirty {
		fmt.Fprintln(writer, "NAME\tSCOPE\tSOURCE\tMODE\tTARGETS\tSTATUS")
	} else {
		fmt.Fprintln(writer, "NAME\tSCOPE\tSOURCE\tMODE\tTARGETS")
	}

	for _, status := range statuses {
		record := status.Record
		recordScope := string(cmp.Or(record.Scope, config.ScopeProject))
		src := formatSourceSummary(record.Source)
		targets := formatTargetsSummary(record.Targets)
		if opts.checkDirty {
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\n", record.Name, recordScope, src, record.Mode, targets, formatHealthBadge(status))
		} else {
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", record.Name, recordScope, src, record.Mode, targets)
		}
	}
	return writer.Flush()
}

func formatSourceSummary(src store.SourceRecord) string {
	if src.Provider == "command" {
		cmdLabel := src.Repo
		if cmdLabel == "" && src.Command != nil {
			cmdLabel = src.Command.DisplayName()
		}
		return "cmd:" + tui.Truncate(strings.Join(strings.Fields(cmdLabel), " "), 40)
	}
	label := src.Repo
	if src.Provider != "" && src.Provider != "local" {
		label = src.Provider + ":" + label
	}
	if src.Ref != "" {
		label += "@" + src.Ref
	} else if src.Commit != "" {
		short := src.Commit
		if len(short) > 7 {
			short = short[:7]
		}
		label += "@" + short
	}
	return label
}

func formatHealthBadge(status store.SkillStatus) string {
	switch {
	case status.Missing && status.Dirty:
		return "[missing, dirty]"
	case status.Missing:
		return "[missing]"
	case status.Dirty:
		return "[dirty]"
	default:
		return "ok"
	}
}
