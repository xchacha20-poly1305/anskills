package cmd

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/config"
)

type pathsOutput struct {
	ConfigFile string `json:"config_file"`
	DataDir    string `json:"data_dir"`
	StoreDir   string `json:"store_dir"`
	StateFile  string `json:"state_file"`
	LogFile    string `json:"log_file"`
}

func newConfigCmd(app *appContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Inspect and manage anskills configuration",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfigShow(cmd, app)
		},
	}

	cmd.AddCommand(
		newConfigPathCmd(app),
		newConfigShowCmd(app),
		newConfigInitCmd(app),
		newConfigProviderCmd(app),
		newConfigTargetCmd(app),
	)
	return cmd
}

func newConfigPathCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "path",
		Short: "Print resolved configuration and data paths",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if app.jsonOut {
				return writeJSON(cmd, pathsOutput{
					ConfigFile: app.paths.ConfigFile,
					DataDir:    app.paths.DataDir,
					StoreDir:   app.paths.StoreDir,
					StateFile:  app.paths.StateFile,
					LogFile:    app.paths.LogFile,
				})
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Config file: %s\n", app.paths.ConfigFile)
			fmt.Fprintf(out, "Data dir:    %s\n", app.paths.DataDir)
			fmt.Fprintf(out, "Store dir:   %s\n", app.paths.StoreDir)
			fmt.Fprintf(out, "State file:  %s\n", app.paths.StateFile)
			fmt.Fprintf(out, "Log file:    %s\n", app.paths.LogFile)
			return nil
		},
	}
}

func newConfigShowCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "show",
		Short: "Print active merged configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runConfigShow(cmd, app)
		},
	}
}

func runConfigShow(cmd *cobra.Command, app *appContext) error {
	return writeJSON(cmd, app.config)
}

func newConfigInitCmd(app *appContext) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write default configuration to config.json",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := config.ResolvePaths(app.configPath)
			if err != nil {
				return err
			}
			if !force {
				if _, err := os.Stat(paths.ConfigFile); err == nil {
					return fmt.Errorf("config file already exists at %s (pass --force to overwrite)", paths.ConfigFile)
				}
			}
			if err := config.Save(paths.ConfigFile, config.Default()); err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, map[string]string{
					"config_file": paths.ConfigFile,
					"status":      "initialized",
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Initialized config at %s\n", paths.ConfigFile)
			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "overwrite existing config file")
	return cmd
}

func newConfigProviderCmd(app *appContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "provider",
		Short: "Manage configured Git hosting providers",
	}

	cmd.AddCommand(
		newConfigProviderAddCmd(app),
		newConfigProviderRemoveCmd(app),
		newConfigProviderListCmd(app),
	)
	return cmd
}

func newConfigProviderAddCmd(app *appContext) *cobra.Command {
	var httpsTmpl, sshTmpl string

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Add or update a Git provider template",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if name == "" {
				return errors.New("provider name cannot be empty")
			}
			if strings.TrimSpace(httpsTmpl) == "" && strings.TrimSpace(sshTmpl) == "" {
				return errors.New("at least --https or --ssh template is required")
			}
			if app.config.Providers == nil {
				app.config.Providers = make(map[string]config.ProviderConfig)
			}
			prov := config.ProviderConfig{
				HTTPSURL: httpsTmpl,
				SSHURL:   sshTmpl,
			}
			app.config.Providers[name] = prov
			if err := config.Save(app.paths.ConfigFile, app.config); err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, map[string]any{
					"name":     name,
					"provider": prov,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved provider %q\n", name)
			return nil
		},
	}

	cmd.Flags().StringVar(&httpsTmpl, "https", "", "HTTPS clone URL template (with %s)")
	cmd.Flags().StringVar(&sshTmpl, "ssh", "", "SSH clone URL template (with %s)")
	return cmd
}

func newConfigProviderRemoveCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a configured Git provider",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if _, ok := app.config.Providers[name]; !ok {
				return fmt.Errorf("unknown provider %q", name)
			}
			delete(app.config.Providers, name)
			if err := config.Save(app.paths.ConfigFile, app.config); err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, map[string]string{
					"removed": name,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed provider %q\n", name)
			return nil
		},
	}
}

func newConfigProviderListCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured Git providers",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if app.jsonOut {
				return writeJSON(cmd, app.config.Providers)
			}
			names := make([]string, 0, len(app.config.Providers))
			for name := range app.config.Providers {
				names = append(names, name)
			}
			slices.Sort(names)
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tHTTPS\tSSH")
			for _, name := range names {
				p := app.config.Providers[name]
				fmt.Fprintf(w, "%s\t%s\t%s\n", name, p.HTTPSURL, p.SSHURL)
			}
			return w.Flush()
		},
	}
}

func newConfigTargetCmd(app *appContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "target",
		Short: "Manage configured skill installation targets",
	}

	cmd.AddCommand(
		newConfigTargetAddCmd(app),
		newConfigTargetRemoveCmd(app),
		newConfigTargetListCmd(app),
	)
	return cmd
}

func newConfigTargetAddCmd(app *appContext) *cobra.Command {
	var projectDir, globalDir string

	cmd := &cobra.Command{
		Use:   "add <name>",
		Short: "Add or update an installation target",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if name == "" {
				return errors.New("target name cannot be empty")
			}
			if strings.TrimSpace(projectDir) == "" && strings.TrimSpace(globalDir) == "" {
				return errors.New("at least --project or --global directory is required")
			}
			if app.config.Targets == nil {
				app.config.Targets = make(map[string]config.TargetConfig)
			}
			t := config.TargetConfig{
				ProjectDir: projectDir,
				GlobalDir:  globalDir,
			}
			app.config.Targets[name] = t
			if err := config.Save(app.paths.ConfigFile, app.config); err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, map[string]any{
					"name":   name,
					"target": t,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Saved target %q\n", name)
			return nil
		},
	}

	cmd.Flags().StringVar(&projectDir, "project", "", "project-local skill directory")
	cmd.Flags().StringVar(&globalDir, "global", "", "global skill directory")
	return cmd
}

func newConfigTargetRemoveCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a configured installation target",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := strings.TrimSpace(args[0])
			if _, ok := app.config.Targets[name]; !ok {
				return fmt.Errorf("unknown target %q", name)
			}
			delete(app.config.Targets, name)
			if err := config.Save(app.paths.ConfigFile, app.config); err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, map[string]string{
					"removed": name,
				})
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed target %q\n", name)
			return nil
		},
	}
}

func newConfigTargetListCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured installation targets",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if app.jsonOut {
				return writeJSON(cmd, app.config.Targets)
			}
			names := make([]string, 0, len(app.config.Targets))
			for name := range app.config.Targets {
				names = append(names, name)
			}
			slices.Sort(names)
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tPROJECT_DIR\tGLOBAL_DIR")
			for _, name := range names {
				t := app.config.Targets[name]
				fmt.Fprintf(w, "%s\t%s\t%s\n", name, t.ProjectDir, t.GlobalDir)
			}
			return w.Flush()
		},
	}
}
