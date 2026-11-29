package cmd

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/autoupdate"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type autoUpdateEnableOptions struct {
	interval        string
	includeProjects bool
	backend         string
}

func newAutoUpdateCmd(app *appContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auto-update",
		Short: "Manage scheduled automatic skill updates",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if app.isInteractive(cmd) {
				return runAutoUpdateInteractive(cmd, app)
			}
			return cmd.Help()
		},
	}

	cmd.AddCommand(
		newAutoUpdateEnableCmd(app),
		newAutoUpdateDisableCmd(app),
		newAutoUpdateStatusCmd(app),
		newAutoUpdateRunCmd(app),
		newAutoUpdateLogsCmd(app),
	)
	return cmd
}

func newAutoUpdateEnableCmd(app *appContext) *cobra.Command {
	opts := &autoUpdateEnableOptions{}

	cmd := &cobra.Command{
		Use:   "enable",
		Short: "Enable and schedule automatic skill updates",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			next := app.config.AutoUpdate
			if next.Interval == "" {
				next.Interval = "daily"
			}
			if next.Backend == "" {
				next.Backend = "auto"
			}

			flagsChanged := cmd.Flags().Changed("interval") ||
				cmd.Flags().Changed("include-projects") ||
				cmd.Flags().Changed("backend")

			if app.isInteractive(cmd) && (app.forceTUI || !flagsChanged) {
				prompted, err := tui.PromptAutoUpdateConfig(next)
				if err != nil {
					return err
				}
				next = prompted
			} else {
				if cmd.Flags().Changed("interval") {
					next.Interval = opts.interval
				}
				if cmd.Flags().Changed("include-projects") {
					next.IncludeProjects = opts.includeProjects
				}
				if cmd.Flags().Changed("backend") {
					next.Backend = opts.backend
				}
			}
			next.Enabled = true

			_, err := autoupdate.ParseInterval(next.Interval)
			if err != nil {
				return err
			}

			sched, err := autoupdate.NewScheduler(app.paths)
			if err != nil {
				return err
			}
			status, err := sched.Enable(cmd.Context(), next)
			if err != nil {
				return err
			}

			app.config.AutoUpdate = next
			err = config.Save(app.paths.ConfigFile, app.config)
			if err != nil {
				return err
			}

			if app.jsonOut {
				return writeJSON(cmd, status)
			}
			printAutoUpdateStatus(cmd, status)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&opts.interval, "interval", "daily", "update interval (hourly, daily, weekly, or Go duration >= 5m)")
	f.BoolVar(&opts.includeProjects, "include-projects", false, "also update registered project-scoped skills")
	f.StringVar(&opts.backend, "backend", "auto", "scheduler backend (auto, systemd, launchd, cron)")

	return cmd
}

func newAutoUpdateDisableCmd(app *appContext) *cobra.Command {
	var backendFlag string

	cmd := &cobra.Command{
		Use:   "disable",
		Short: "Disable scheduled automatic skill updates",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			backend := cmp.Or(backendFlag, app.config.AutoUpdate.Backend)

			sched, err := autoupdate.NewScheduler(app.paths)
			if err != nil {
				return err
			}
			err = sched.Disable(cmd.Context(), autoupdate.Backend(backend))
			if err != nil {
				return err
			}

			app.config.AutoUpdate.Enabled = false
			err = config.Save(app.paths.ConfigFile, app.config)
			if err != nil {
				return err
			}

			if app.jsonOut {
				return writeJSON(cmd, map[string]any{
					"enabled": false,
					"backend": backend,
				})
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Auto-update disabled.")
			return nil
		},
	}

	cmd.Flags().StringVar(&backendFlag, "backend", "", "scheduler backend (auto, systemd, launchd, cron)")
	return cmd
}

func newAutoUpdateStatusCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show auto-update scheduler status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sched, err := autoupdate.NewScheduler(app.paths)
			if err != nil {
				return err
			}
			status, err := sched.Status(cmd.Context(), app.config.AutoUpdate)
			if err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, status)
			}
			printAutoUpdateStatus(cmd, status)
			return nil
		},
	}
}

func newAutoUpdateRunCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "run",
		Short: "Run automatic skill updates immediately and record log entry",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			updateResult, runErr := app.manager.Update(cmd.Context(), store.UpdateRequest{
				AllProjects: app.config.AutoUpdate.IncludeProjects,
			})

			var runResults []autoupdate.RunResult
			if updateResult != nil {
				runResults = make([]autoupdate.RunResult, 0, len(updateResult.Items))
				for _, item := range updateResult.Items {
					scope := string(cmp.Or(item.Scope, config.ScopeProject))
					runResults = append(runResults, autoupdate.RunResult{
						Name:      item.Name,
						Scope:     scope,
						Status:    string(item.Status),
						OldCommit: item.OldCommit,
						NewCommit: item.NewCommit,
					})
				}
			}

			logErr := autoupdate.RecordRunLog(app.paths.LogFile, runResults, runErr)
			if runErr != nil {
				return runErr
			}
			if logErr != nil {
				return logErr
			}

			if runResults == nil {
				runResults = []autoupdate.RunResult{}
			}
			if app.jsonOut {
				return writeJSON(cmd, runResults)
			}

			out := cmd.OutOrStdout()
			if len(runResults) == 0 {
				fmt.Fprintln(out, "Auto-update run complete: no skills checked.")
				return nil
			}
			for _, r := range runResults {
				fmt.Fprintf(out, "%s (%s): %s\n", r.Name, r.Scope, r.Status)
			}
			return nil
		},
	}
}

func newAutoUpdateLogsCmd(app *appContext) *cobra.Command {
	var lines int

	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Display recent auto-update run log entries",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, err := autoupdate.ReadLogs(app.paths.LogFile, lines)
			if err != nil {
				return err
			}
			if entries == nil {
				entries = []string{}
			}
			if app.jsonOut {
				return writeJSON(cmd, entries)
			}
			out := cmd.OutOrStdout()
			if len(entries) == 0 {
				fmt.Fprintln(out, "No auto-update logs found.")
				return nil
			}
			for _, line := range entries {
				fmt.Fprintln(out, line)
			}
			return nil
		},
	}

	cmd.Flags().IntVarP(&lines, "lines", "n", 50, "maximum number of log lines to display")
	return cmd
}

func runAutoUpdateInteractive(cmd *cobra.Command, app *appContext) error {
	prompted, err := tui.PromptAutoUpdateConfig(app.config.AutoUpdate)
	if err != nil {
		return err
	}
	prompted.Enabled = true

	sched, err := autoupdate.NewScheduler(app.paths)
	if err != nil {
		return err
	}
	status, err := sched.Enable(cmd.Context(), prompted)
	if err != nil {
		return err
	}

	app.config.AutoUpdate = prompted
	if err := config.Save(app.paths.ConfigFile, app.config); err != nil {
		return err
	}
	printAutoUpdateStatus(cmd, status)
	return nil
}

func printAutoUpdateStatus(cmd *cobra.Command, status autoupdate.Status) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Enabled:          %t\n", status.Enabled)
	fmt.Fprintf(out, "Active:           %t\n", status.Active)
	fmt.Fprintf(out, "Backend:          %s\n", status.Backend)
	fmt.Fprintf(out, "Interval:         %s\n", status.Interval)
	fmt.Fprintf(out, "Include projects: %t\n", status.IncludeProjects)
	if len(status.UnitPaths) > 0 {
		fmt.Fprintf(out, "Units:            %s\n", strings.Join(status.UnitPaths, ", "))
	}
	if status.LogFile != "" {
		fmt.Fprintf(out, "Log file:         %s\n", status.LogFile)
	}
	if status.LastRun != "" {
		fmt.Fprintf(out, "Last run:         %s\n", status.LastRun)
	}
}
