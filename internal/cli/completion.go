package cli

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
)

func newCompletionCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "completion [bash|zsh|fish|powershell]",
		Short: "Generate shell completion scripts",
		Long: `To load completions:

Bash:
  source <(serverpulse completion bash)

Zsh:
  source <(serverpulse completion zsh)

Fish:
  serverpulse completion fish | source

PowerShell:
  serverpulse completion powershell | Out-String | Invoke-Expression
`,
		DisableFlagsInUseLine: true,
		ValidArgs:             []string{"bash", "zsh", "fish", "powershell"},
		Args:                  cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			switch args[0] {
			case "bash":
				return cmd.Root().GenBashCompletionV2(out, true)
			case "zsh":
				return cmd.Root().GenZshCompletion(out)
			case "fish":
				return cmd.Root().GenFishCompletion(out, true)
			case "powershell":
				return cmd.Root().GenPowerShellCompletionWithDesc(out)
			}
			return nil
		},
	}
	return cmd
}

func completeNodeIDs(configPath *string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		nodes := cachedNodeIDs(*configPath)
		var out []string
		for _, id := range nodes {
			if strings.HasPrefix(id, toComplete) {
				out = append(out, id)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

func completeNodeContainer(configPath *string) func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 || strings.Contains(toComplete, "/") {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		nodes := cachedNodeIDs(*configPath)
		var out []string
		for _, id := range nodes {
			cand := id + "/"
			if strings.HasPrefix(cand, toComplete) {
				out = append(out, cand)
			}
		}
		return out, cobra.ShellCompDirectiveNoSpace | cobra.ShellCompDirectiveNoFileComp
	}
}

func cachedNodeIDs(configPath string) []string {
	var cfg cliconfig.Config
	if c, err := cliconfig.Load(configPath); err == nil {
		cfg = c.Config
	}

	seen := map[string]bool{}
	if cache := openNodeCache(&cfg); cache != nil {
		for _, entry := range cache.Load() {
			if entry.MasterNodeID != "" {
				seen[entry.MasterNodeID] = true
			}
			for _, w := range entry.Nodes {
				if w.NodeID != "" {
					seen[w.NodeID] = true
				}
			}
		}
	}
	for _, ep := range cfg.Endpoints {
		for _, fb := range ep.Fallback {
			if fb.NodeID != "" {
				seen[fb.NodeID] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}
