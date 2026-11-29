package cmd

import (
	"fmt"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/xchacha20-poly1305/anskills/builtins"
	"github.com/xchacha20-poly1305/anskills/discover"
	"github.com/xchacha20-poly1305/anskills/store"
	"github.com/xchacha20-poly1305/anskills/tui"
)

type builtinInstallOptions struct {
	scope   string
	global  bool
	project bool
	targets []string
	paths   []string
	link    bool
	copy    bool
	force   bool
}

type builtinShowOutput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

func newBuiltinCmd(app *appContext) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "builtin",
		Short: "Inspect and install embedded built-in skills",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if app.isInteractive(cmd) {
				return runBuiltinInteractive(cmd, app)
			}
			return cmd.Help()
		},
	}

	cmd.AddCommand(
		newBuiltinListCmd(app),
		newBuiltinShowCmd(app),
		newBuiltinInstallCmd(app),
	)
	return cmd
}

func newBuiltinListCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List embedded built-in skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			skills, err := builtins.List()
			if err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, skills)
			}
			out := cmd.OutOrStdout()
			if len(skills) == 0 {
				fmt.Fprintln(out, "No built-in skills available.")
				return nil
			}
			writer := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(writer, "NAME\tDESCRIPTION")
			for _, s := range skills {
				fmt.Fprintf(writer, "%s\t%s\n", s.Name, s.Description)
			}
			return writer.Flush()
		},
	}
}

func newBuiltinShowCmd(app *appContext) *cobra.Command {
	return &cobra.Command{
		Use:   "show <name>",
		Short: "Print the full SKILL.md content of a built-in skill",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			skill, err := builtins.Get(args[0])
			if err != nil {
				return err
			}
			if app.jsonOut {
				return writeJSON(cmd, builtinShowOutput{
					Name:        skill.Name,
					Description: skill.Description,
					Content:     skill.Content,
				})
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), skill.Content)
			return err
		},
	}
}

func newBuiltinInstallCmd(app *appContext) *cobra.Command {
	opts := &builtinInstallOptions{}

	cmd := &cobra.Command{
		Use:   "install [names...]",
		Short: "Install one or more built-in skills (defaults to all)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runBuiltinInstall(cmd, app, args, opts)
		},
	}

	flags := cmd.Flags()
	flags.StringVar(&opts.scope, "scope", "", "install scope (global, project, custom)")
	flags.BoolVarP(&opts.global, "global", "g", false, "install globally")
	flags.BoolVarP(&opts.project, "project", "p", false, "install into current project")
	flags.StringSliceVarP(&opts.targets, "target", "t", nil, "target tool name (repeatable)")
	flags.StringSliceVar(&opts.paths, "path", nil, "custom install directory path (repeatable)")
	flags.BoolVar(&opts.link, "link", false, "symlink targets from canonical store")
	flags.BoolVar(&opts.copy, "copy", false, "copy skill files directly into targets")
	flags.BoolVarP(&opts.force, "force", "f", false, "overwrite existing target files or symlinks")

	return cmd
}

func runBuiltinInstall(cmd *cobra.Command, app *appContext, args []string, opts *builtinInstallOptions) error {
	var names []string
	if len(args) == 0 {
		all, err := builtins.List()
		if err != nil {
			return err
		}
		for _, s := range all {
			names = append(names, s.Name)
		}
	} else {
		names = args
	}

	items := make([]store.BuiltinSkill, 0, len(names))
	for _, name := range names {
		subFS, err := builtins.FS(name)
		if err != nil {
			return err
		}
		items = append(items, store.BuiltinSkill{
			Name: name,
			FS:   subFS,
		})
	}

	destination, err := resolveInstallDestination(
		app,
		app.isInteractive(cmd),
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

	installResult, err := app.manager.InstallBuiltin(cmd.Context(), store.BuiltinInstallRequest{
		Skills:      items,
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

func runBuiltinInteractive(cmd *cobra.Command, app *appContext) error {
	allSkills, err := builtins.List()
	if err != nil {
		return err
	}
	discSkills := make([]discover.Skill, 0, len(allSkills))
	for _, skill := range allSkills {
		discSkills = append(discSkills, discover.Skill{
			Name:        skill.Name,
			Description: skill.Description,
			Subpath:     skill.Name,
		})
	}
	selected, err := tui.SelectSkills(discSkills)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(selected))
	for _, skill := range selected {
		names = append(names, skill.Name)
	}
	return runBuiltinInstall(cmd, app, names, &builtinInstallOptions{})
}
