package cmd

import (
	"context"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/store"
)

var flagSessionsAll bool

var sessionsCmd = &cobra.Command{
	Use:   "sessions",
	Short: "List saved chat sessions for the current directory (or --all projects)",
	RunE: func(_ *cobra.Command, _ []string) error {
		workDir, err := os.Getwd()
		if err != nil {
			return err
		}

		cfg, err := config.Load(flagConfigPath, workDir)
		if err != nil {
			return err
		}

		ctx := context.Background()

		if flagSessionsAll {
			projects, err := store.ListAllProjects(cfg.DataDir)
			if err != nil {
				return err
			}
			if len(projects) == 0 {
				fmt.Println("No saved sessions found.")

				return nil
			}
			for _, p := range projects {
				fs, err := store.OpenProjectBySlug(cfg.DataDir, p.Slug)
				if err != nil {
					continue
				}
				sessions, err := fs.ListSessions(ctx)
				if err != nil || len(sessions) == 0 {
					continue
				}
				fmt.Printf("\nProject: %s\n", p.WorkDir)
				printSessionTable(sessions)
			}

			return nil
		}

		fs, _, err := store.OpenForWorkDir(cfg.DataDir, workDir)
		if err != nil {
			return err
		}

		sessions, err := fs.ListSessions(ctx)
		if err != nil {
			return err
		}
		if len(sessions) == 0 {
			fmt.Printf("No saved sessions for %s\n", workDir)

			return nil
		}

		fmt.Printf("Sessions for %s:\n", workDir)
		printSessionTable(sessions)

		return nil
	},
}

func init() {
	sessionsCmd.Flags().BoolVar(&flagSessionsAll, "all", false, "List sessions across all project directories")
}

func printSessionTable(sessions []store.SessionMeta) {
	for _, s := range sessions {
		title := s.Title
		if title == "" {
			title = "(untitled)"
		}
		fmt.Printf("  %-18s  %-10s  %-22s  %s  %s\n",
			s.ID,
			s.Agent,
			s.Model,
			s.UpdatedAt.Local().Format("2006-01-02 15:04"),
			title,
		)
	}
}
