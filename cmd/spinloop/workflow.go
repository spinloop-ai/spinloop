// The `workflow` command family manages repository-backed workflow bundles in
// spinloop's machine-local cache.
package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/spinloop-ai/spinloop/internal/workflowrepo"
)

// workflowCmd builds the `workflow` group.
func workflowCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "workflow",
		Short: "manage repository workflows",
		Long: `manage repository-backed workflows in spinloop's machine-local cache.
Each workflow is identified by its Git repository and directory path. The
official spinloop-workflows repository is the default; --repo selects another
repository or a local Git mirror.`,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          groupFallback,
	}
	c.AddCommand(workflowListCmd(), workflowPullCmd(), workflowRemoveCmd(), workflowShowCmd())
	return c
}

func workflowListCmd() *cobra.Command {
	var repo string
	c := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "list available workflows",
		Long: `list the workflows in a repository with their cache state. Each
line contains the workflow ID, a tab, and either cached or available.`,
		Args:              cobra.NoArgs,
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: noPositionals,
		RunE: func(c *cobra.Command, _ []string) error {
			resolve(c)
			cache, err := workflowrepo.NewCache()
			if err != nil {
				return err
			}
			repository, err := workflowrepo.ParseRepository(repo)
			if err != nil {
				return err
			}
			workflowProgress("listing workflows in %s", repository.Display)
			workflows, err := cache.List(repository)
			if err != nil {
				return err
			}
			for _, info := range workflows {
				state := "available"
				if info.Cached {
					state = "cached"
				}
				fmt.Fprintf(c.OutOrStdout(), "%s\t%s\n", info.Reference.ID(), state)
			}
			return nil
		},
	}
	workflowRepoFlag(c, &repo)
	return c
}

func workflowPullCmd() *cobra.Command {
	var repo string
	c := &cobra.Command{
		Use:   "pull <workflow>...",
		Short: "pull workflows",
		Long: `fetch or refresh workflow definitions and their associated files in
spinloop's cache. A path-only argument uses --repo or the official default;
a fully qualified repository/path ID names its repository directly.`,
		Args:              cobra.MinimumNArgs(1),
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: workflowSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			refs, err := workflowReferences(c, args, repo)
			if err != nil {
				return err
			}
			cache, err := workflowrepo.NewCache()
			if err != nil {
				return err
			}
			for _, ref := range refs {
				workflowProgress("pulling %s", ref.ID())
				if _, err := cache.Pull(ref); err != nil {
					return err
				}
				fmt.Fprintf(c.OutOrStdout(), "pulled %s\n", ref.ID())
			}
			return nil
		},
	}
	workflowRepoFlag(c, &repo)
	return c
}

func workflowRemoveCmd() *cobra.Command {
	var repo string
	c := &cobra.Command{
		Use:     "rm <workflow>...",
		Aliases: []string{"remove"},
		Short:   "remove cached workflows",
		Long: `remove workflow bundles from spinloop's cache without changing the
repository or any project file.`,
		Args:              cobra.MinimumNArgs(1),
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: workflowSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			refs, err := workflowReferences(c, args, repo)
			if err != nil {
				return err
			}
			cache, err := workflowrepo.NewCache()
			if err != nil {
				return err
			}
			for _, ref := range refs {
				if err := cache.Remove(ref); err != nil {
					return err
				}
				fmt.Fprintf(c.OutOrStdout(), "removed %s\n", ref.ID())
			}
			return nil
		},
	}
	workflowRepoFlag(c, &repo)
	return c
}

func workflowShowCmd() *cobra.Command {
	var repo string
	c := &cobra.Command{
		Use:   "show <workflow>",
		Short: "show a workflow definition",
		Long: `print a workflow's workflow.yaml, fetching it into the cache when
necessary. Standard output carries only the YAML definition.`,
		Args:              cobra.ExactArgs(1),
		SilenceErrors:     true,
		SilenceUsage:      true,
		ValidArgsFunction: workflowSlot,
		RunE: func(c *cobra.Command, args []string) error {
			resolve(c)
			refs, err := workflowReferences(c, args, repo)
			if err != nil {
				return err
			}
			cache, err := workflowrepo.NewCache()
			if err != nil {
				return err
			}
			ref := refs[0]
			if !cache.Cached(ref) {
				workflowProgress("pulling %s", ref.ID())
			}
			data, err := cache.Show(ref)
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(c.OutOrStdout(), string(data))
			return err
		},
	}
	workflowRepoFlag(c, &repo)
	return c
}

func workflowRepoFlag(c *cobra.Command, repo *string) {
	c.Flags().StringVar(repo, "repo", workflowrepo.DefaultRepo, "read this git repository")
	compRegister(c, "repo", compNoValues)
}

func workflowReferences(c *cobra.Command, args []string, repo string) ([]workflowrepo.Reference, error) {
	refs := make([]workflowrepo.Reference, 0, len(args))
	repoSet := c.Flags().Changed("repo")
	for _, arg := range args {
		ref, err := workflowrepo.ParseReference(arg, repo, repoSet)
		if err != nil {
			return nil, err
		}
		refs = append(refs, ref)
	}
	return refs, nil
}

func workflowProgress(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

// workflowSlot suppresses filename suggestions without making a network call
// during completion. Cached-ID candidates can be added here later without
// changing the command tree.
func workflowSlot(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// cmdWorkflow is the test seam for the workflow command group.
func cmdWorkflow(args []string) error { return execCmd(workflowCmd(), args) }
