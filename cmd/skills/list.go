package skills

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/pkg/config"
	pkgskills "github.com/Shonei/agents/pkg/skills"
	"github.com/Shonei/agents/pkg/utils"
)

func init() {
	utils.RegisterResource(pkgskills.Skill{}, []string{"Name", "Scope", "Path", "Description"})
}

type listCommand struct {
	configFactory *config.ConfigFactory
}

// NewListCommand implements `agents skills list`.
func NewListCommand(c *config.ConfigFactory) *cobra.Command {
	lc := &listCommand{
		configFactory: c,
	}

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List discovered skills from local (.skills, skills) and global (~/agents/skills) directories",
		Args:  cobra.NoArgs,
		Run:   lc.Run,
	}

	return cmd
}

func (lc *listCommand) Run(cmd *cobra.Command, args []string) {
	cwd, err := os.Getwd()
	if err != nil {
		utils.NewExitError().WithMessage("failed to get current directory").WithReason(err).Done()
	}

	discovered, err := pkgskills.Discover(cwd, pkgskills.DefaultGlobalDir())
	if err != nil {
		utils.NewExitError().WithMessage("failed to discover skills").WithReason(err).Done()
	}

	lc.configFactory.Print(discovered)
}
