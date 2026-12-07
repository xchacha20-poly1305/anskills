package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type syncOptions struct {
	frozen        bool
	force         bool
	allowCommands bool
}

func newSyncCmd(app *appContext) *cobra.Command {
	options := &syncOptions{}

	command := &cobra.Command{
		Use:   "sync",
		Short: "Restore project-scoped skills from anskills.lock.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSync(cmd, app, options)
		},
	}

	flags := command.Flags()
	flags.BoolVar(&options.frozen, "frozen", false, "verify content hashes match anskills.lock.json")
	flags.BoolVarP(&options.force, "force", "f", false, "overwrite existing target files or symlinks")
	flags.BoolVar(&options.allowCommands, "allow-commands", false, "allow executing command-sourced skills recorded in anskills.lock.json")

	return command
}

func runSync(cmd *cobra.Command, app *appContext, opts *syncOptions) error {
	_, _, cwd, err := detectProjectRoot()
	if err != nil {
		return err
	}
	projectRoot, found := config.FindProjectRoot(cwd)
	if !found || !lockFileExists(projectRoot) {
		return fmt.Errorf("no %s found in %s or parent directories", store.ProjectLockFile, cwd)
	}

	allowCommands := opts.allowCommands
	if !allowCommands && app.isInteractive(cmd) {
		lock, lockErr := store.LoadProjectLock(projectRoot)
		if lockErr != nil {
			return lockErr
		}
		var cmdDescriptions []string
		seenCmds := make(map[string]bool)
		for _, rec := range lock.Skills {
			if rec.Source.Provider != "command" || rec.Source.Command == nil {
				continue
			}
			key := rec.Source.Command.CanonicalKey()
			if !seenCmds[key] {
				seenCmds[key] = true
				cmdDescriptions = append(cmdDescriptions, rec.Source.Command.DisplayName())
			}
		}
		if len(cmdDescriptions) > 0 {
			confirmed, confirmErr := tui.ConfirmSyncCommands(cmdDescriptions)
			if confirmErr != nil {
				return confirmErr
			}
			if !confirmed {
				return errors.New("sync cancelled: lockfile command execution was not approved")
			}
			allowCommands = true
		}
	}

	syncResult, err := app.manager.Sync(cmd.Context(), store.SyncRequest{
		ProjectRoot:   projectRoot,
		Frozen:        opts.frozen,
		Force:         opts.force,
		AllowCommands: allowCommands,
	})
	if err != nil {
		return err
	}

	if app.jsonOut {
		return writeJSON(cmd, syncResult)
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Synced %d skill(s) in %s:\n", len(syncResult.Items), syncResult.ProjectRoot)
	for _, item := range syncResult.Items {
		fmt.Fprintf(out, "  - %s -> %s\n", item.Name, formatTargetsSummary(item.Targets))
	}
	return nil
}
