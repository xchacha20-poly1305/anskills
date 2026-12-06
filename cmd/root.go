// Package cmd implements the Cobra CLI commands for anskills.
package cmd

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
	"golang.org/x/term"
)

var Version = "dev"

type appContext struct {
	configPath    string
	forceTUI      bool
	noInteractive bool
	yes           bool
	jsonOut       bool
	verbose       bool

	paths   config.Paths
	config  *config.Config
	manager *store.Manager

	// interactiveOverride lets tests control terminal detection without altering os.Stdin.
	interactiveOverride *bool
}

// NewRootCmd constructs a fresh root Cobra command with isolated per-instance state.
func NewRootCmd() *cobra.Command {
	app := &appContext{}

	root := &cobra.Command{
		Use:           "anskills",
		Short:         "Manage AI agent skills across tools and repositories",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if shouldSkipConfigLoad(cmd) {
				return nil
			}
			return app.init(cmd)
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !app.isInteractive(cmd) {
				return cmd.Help()
			}
			return app.runInteractiveMenu(cmd)
		},
	}

	persistentFlags := root.PersistentFlags()
	persistentFlags.StringVar(&app.configPath, "config", "", "path to config file")
	persistentFlags.BoolVar(&app.forceTUI, "tui", false, "force interactive mode")
	persistentFlags.BoolVar(&app.noInteractive, "no-interactive", false, "disable interactive prompts")
	persistentFlags.BoolVarP(&app.yes, "yes", "y", false, "accept defaults without prompting")
	persistentFlags.BoolVar(&app.jsonOut, "json", false, "emit structured JSON output")
	persistentFlags.BoolVarP(&app.verbose, "verbose", "v", false, "print verbose git and filesystem diagnostics to stderr")

	root.AddCommand(
		newAddCmd(app),
		newListCmd(app),
		newTargetCmd(app),
		newUpdateCmd(app),
		newRemoveCmd(app),
		newSyncCmd(app),
		newBuiltinCmd(app),
		newAutoUpdateCmd(app),
		newConfigCmd(app),
	)

	return root
}

// Execute runs the root command with ctx and prints errors to stderr.
func Execute(ctx context.Context) error {
	root := NewRootCmd()
	err := root.ExecuteContext(ctx)
	if err != nil {
		jsonMode, _ := root.PersistentFlags().GetBool("json")
		if jsonMode {
			_ = writeIndentedJSON(root.ErrOrStderr(), map[string]string{"error": err.Error()})
		} else {
			fmt.Fprintf(root.ErrOrStderr(), "Error: %v\n", err)
		}
		return err
	}
	return nil
}

func shouldSkipConfigLoad(cmd *cobra.Command) bool {
	path := cmd.CommandPath()
	return cmd.Name() == "version" ||
		cmd.Name() == "help" ||
		strings.HasPrefix(cmd.Name(), "__complete") ||
		path == "anskills config init"
}

func (a *appContext) init(cmd *cobra.Command) error {
	paths, err := config.ResolvePaths(a.configPath)
	if err != nil {
		return err
	}
	cfg, err := config.Load(paths.ConfigFile)
	if err != nil {
		return err
	}
	var verboseOut io.Writer
	if a.verbose {
		verboseOut = cmd.ErrOrStderr()
	}
	a.paths = paths
	a.config = cfg
	a.manager = store.NewManager(cfg, paths, verboseOut)
	return nil
}

func (a *appContext) isInteractive(_ *cobra.Command) bool {
	if a.noInteractive || a.yes || a.jsonOut {
		return false
	}
	if a.forceTUI {
		return true
	}
	if a.interactiveOverride != nil {
		return *a.interactiveOverride
	}
	return term.IsTerminal(int(os.Stdin.Fd()))
}

func (a *appContext) runInteractiveMenu(cmd *cobra.Command) error {
	for {
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		action, err := tui.PickMainAction()
		if err != nil {
			if errors.Is(err, huh.ErrUserAborted) {
				return nil
			}
			return err
		}

		var actionErr error
		switch action {
		case tui.ActionAdd:
			actionErr = runAdd(cmd, a, nil, &addOptions{})
		case tui.ActionList:
			actionErr = runList(cmd, a, &listOptions{scope: "all", checkDirty: true})
		case tui.ActionTarget:
			actionErr = runTargetInteractive(cmd, a, nil, "")
		case tui.ActionUpdate:
			actionErr = runUpdate(cmd, a, nil, &updateOptions{})
		case tui.ActionRemove:
			actionErr = runRemove(cmd, a, nil, &removeOptions{})
		case tui.ActionSync:
			actionErr = runSync(cmd, a, &syncOptions{})
		case tui.ActionAutoUpdate:
			actionErr = runAutoUpdateInteractive(cmd, a)
		case tui.ActionBuiltin:
			actionErr = runBuiltinInteractive(cmd, a)
		case tui.ActionConfig:
			actionErr = runConfigShow(cmd, a)
		case tui.ActionQuit:
			return nil
		default:
			return nil
		}

		if actionErr != nil {
			if errors.Is(actionErr, huh.ErrUserAborted) {
				continue
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "Error: %v\n", actionErr)
		}
		fmt.Fprintln(cmd.OutOrStdout())
	}
}

func writeJSON(cmd *cobra.Command, v any) error {
	return writeIndentedJSON(cmd.OutOrStdout(), v)
}

func writeIndentedJSON(w io.Writer, v any) error {
	err := json.MarshalWrite(w, v, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, "\n")
	return err
}

func resolveScopeFlags(rawScope string, globalFlag, projectFlag bool) (config.Scope, error) {
	if globalFlag && projectFlag {
		return "", errors.New("--global and --project are mutually exclusive")
	}

	var flagScope config.Scope
	switch {
	case globalFlag:
		flagScope = config.ScopeGlobal
	case projectFlag:
		flagScope = config.ScopeProject
	}

	trimmed := strings.TrimSpace(rawScope)
	if trimmed != "" {
		parsed := config.Scope(trimmed)
		switch parsed {
		case config.ScopeGlobal, config.ScopeProject, config.ScopeCustom:
		default:
			return "", fmt.Errorf("invalid scope %q (expected global, project, or custom)", rawScope)
		}
		if flagScope != "" && flagScope != parsed {
			return "", fmt.Errorf("--scope %s conflicts with -%s", parsed, string(flagScope[0]))
		}
		return parsed, nil
	}
	return flagScope, nil
}

func detectProjectRoot() (root string, hasProject bool, cwd string, err error) {
	cwd, err = os.Getwd()
	if err != nil {
		return "", false, "", fmt.Errorf("resolving working directory: %w", err)
	}
	root, hasProject = config.FindProjectRoot(cwd)
	return root, hasProject, cwd, nil
}

func formatTargetsSummary(targets []store.TargetRecord) string {
	if len(targets) == 0 {
		return "-"
	}
	names := make([]string, 0, len(targets))
	for _, t := range targets {
		if t.Target == "custom" {
			names = append(names, t.Path)
		} else {
			names = append(names, t.Target)
		}
	}
	return strings.Join(names, ", ")
}

func toInstalledItems(statuses []store.SkillStatus) []tui.InstalledItem {
	items := make([]tui.InstalledItem, 0, len(statuses))
	for _, status := range statuses {
		record := status.Record
		scopeStr := string(cmp.Or(record.Scope, config.ScopeProject))
		source := record.Source.Repo
		if record.Source.Provider != "" && record.Source.Provider != "local" {
			source = record.Source.Provider + ":" + source
		}
		if record.Source.Ref != "" {
			source += "@" + record.Source.Ref
		}
		items = append(items, tui.InstalledItem{
			ID:      record.ID,
			Name:    record.Name,
			Scope:   scopeStr,
			Source:  source,
			Targets: formatTargetsSummary(record.Targets),
			Dirty:   status.Dirty,
		})
	}
	return items
}

func resolveListOrLockRoot(scope config.Scope) (projectRoot string, hasProject bool, err error) {
	root, hasProj, cwd, err := detectProjectRoot()
	if err != nil {
		return "", false, err
	}
	if hasProj {
		return root, true, nil
	}
	if scope == config.ScopeProject {
		return cwd, false, nil
	}
	return "", false, nil
}

func lockFileExists(dir string) bool {
	if dir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, store.ProjectLockFile))
	return err == nil && !info.IsDir()
}
