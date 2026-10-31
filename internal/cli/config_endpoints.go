package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/auth"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func newConfigAddCmd(configPath *string) *cobra.Command {
	var (
		token  string
		noTest bool
		force  bool
	)
	cmd := &cobra.Command{
		Use:   "add NAME=HOST[:PORT]",
		Short: "Add an endpoint to the existing CLI config (tests the connection first)",
		Example: `  serverpulse config add vps=vps:7443
  serverpulse config add stb2=100.101.129.21          # port defaults to 7443
  serverpulse config add lab=lab:7443 --token spk_...  # endpoint with its own token`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				return err
			}
			ep, err := cliconfig.ParseEndpointFlag(args[0])
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}
			ep.Address = withPort(ep.Address)
			ep.Token = token
			if token != "" && !strings.HasPrefix(token, auth.TokenPrefix) {
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("the token should start with %q", auth.TokenPrefix))
			}

			raw, err := os.ReadFile(l.Path)
			if err != nil {
				return err
			}
			edited, err := cliconfig.AddEndpoint(raw, ep)
			if err != nil {
				return exitcode.Wrap(exitcode.Usage, err)
			}

			out := cmd.OutOrStdout()
			if !noTest {
				t := client.Target{Name: ep.Name, Address: ep.Address, Token: l.Config.TokenFor(ep)}
				info, err := agentInfo(cmd.Context(), t)
				if err != nil {
					fmt.Fprintf(out, "  ✗ %s %s: %s\n", ep.Name, ep.Address, client.Describe(err))
					if !force {
						return exitcode.Wrap(client.ExitCode(err), errors.New("endpoint not added (use --force to add it anyway)"))
					}
				} else {
					fmt.Fprintf(out, "  ✓ %s %s: node %s, agent %s\n", ep.Name, ep.Address, info.GetNodeId(), info.GetVersion())
				}
			}
			if err := replaceFile(l.Path, edited); err != nil {
				return err
			}
			fmt.Fprintf(out, "Added %s (%s) to %s. Restart the dashboard to see it.\n", ep.Name, ep.Address, l.Path)
			return nil
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "token for this endpoint only (default: the config's token)")
	cmd.Flags().BoolVar(&noTest, "no-test", false, "do not test the connection before saving")
	cmd.Flags().BoolVar(&force, "force", false, "save even if the connection test fails")
	return cmd
}

func newConfigRemoveCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "remove NAME",
		Short: "Remove an endpoint from the CLI config",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				return err
			}
			raw, err := os.ReadFile(l.Path)
			if err != nil {
				return err
			}
			edited, err := cliconfig.RemoveEndpoint(raw, args[0])
			if err != nil {
				return exitcode.Wrap(exitcode.NotFound, err)
			}
			if err := replaceFile(l.Path, edited); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Removed %s from %s.\n", args[0], l.Path)
			return nil
		},
	}
}

func newConfigListCmd(configPath *string) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List configured endpoints",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "NAME\tADDRESS\tTOKEN")
			for _, ep := range l.Config.Endpoints {
				src := "config"
				switch {
				case os.Getenv("SERVERPULSE_TOKEN") != "":
					src = "$SERVERPULSE_TOKEN"
				case ep.Token != "":
					src = "own"
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\n", ep.Name, ep.Address, src)
			}
			tw.Flush()
			fmt.Fprintf(cmd.OutOrStdout(), "\n(%s)\n", l.Path)
			return nil
		},
	}
}

// replaceFile writes data atomically, keeping the file's permissions.
func replaceFile(path string, data []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
