package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
)

type syncOptions struct {
	frozen bool
	force  bool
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

	syncResult, err := app.manager.Sync(cmd.Context(), store.SyncRequest{
		ProjectRoot: projectRoot,
		Frozen:      opts.frozen,
		Force:       opts.force,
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
