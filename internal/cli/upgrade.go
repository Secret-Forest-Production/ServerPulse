package cli

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/upgrade"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

type cliUpgradeEnv struct {
	repoURL        string
	httpClient     *http.Client
	currentVersion string
	executable     func() (string, error)
}

func systemCLIUpgradeEnv() cliUpgradeEnv {
	return cliUpgradeEnv{
		repoURL:        upgrade.DefaultRepoURL,
		currentVersion: version.Version,
		executable:     os.Executable,
	}
}

func newUpgradeCmd() *cobra.Command {
	return newUpgradeCmdWithEnv(systemCLIUpgradeEnv())
}

func newUpgradeCmdWithEnv(env cliUpgradeEnv) *cobra.Command {
	var (
		targetVer string
		checkOnly bool
		force     bool
		repoURL   string
	)
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Download and install the latest ServerPulse CLI binary from GitHub",
		Long: `Checks GitHub Releases for a newer ServerPulse binary matching this OS and
architecture, verifies its SHA-256 checksum, and replaces the current binary.

For Linux agent nodes managed by systemd, use "sudo serverpulse agent upgrade"
instead so the systemd unit and service are updated and restarted safely.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			repo := env.repoURL
			if repoURL != "" {
				repo = repoURL
			}
			opts := upgrade.Options{
				RepoURL:        repo,
				HTTPClient:     env.httpClient,
				CurrentVersion: env.currentVersion,
				TargetVersion:  targetVer,
				Force:          force,
			}
			plan, err := upgrade.Resolve(cmd.Context(), opts)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if checkOnly {
				if plan.UpToDate {
					fmt.Fprintf(out, "serverpulse is up to date (%s).\n", plan.CurrentVersion)
					return nil
				}
				fmt.Fprintf(out, "Update available: %s -> %s (%s)\n", plan.CurrentVersion, plan.TargetVersion, plan.AssetName)
				return nil
			}

			if plan.UpToDate {
				fmt.Fprintf(out, "serverpulse is already up to date (%s).\n", plan.CurrentVersion)
				return nil
			}
			if plan.CurrentVersion == "dev" && !force && targetVer == "" {
				return exitcode.Wrap(exitcode.Usage, errors.New("current build is \"dev\"; pass --force or --version <tag> to replace it"))
			}

			exeFn := env.executable
			if exeFn == nil {
				exeFn = os.Executable
			}
			exe, err := exeFn()
			if err != nil {
				return err
			}
			if resolved, err := filepath.EvalSymlinks(exe); err == nil {
				exe = resolved
			}

			tmpDir, err := os.MkdirTemp("", "serverpulse-cli-upgrade-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmpDir)

			tmpBin := filepath.Join(tmpDir, upgrade.BinaryName(runtime.GOOS))
			fmt.Fprintf(out, "Downloading %s (%s)...\n", plan.TargetVersion, plan.AssetName)
			if err := upgrade.DownloadBinary(cmd.Context(), opts, plan, tmpBin); err != nil {
				return err
			}

			if err := upgrade.ReplaceBinary(tmpBin, exe); err != nil {
				if os.IsPermission(err) {
					return exitcode.Wrap(exitcode.Denied, fmt.Errorf("replace %s: %w (try running with elevated permissions)", exe, err))
				}
				return err
			}

			fmt.Fprintf(out, "Upgraded serverpulse: %s -> %s (%s)\n", plan.CurrentVersion, plan.TargetVersion, exe)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&targetVer, "version", "", "install a specific release tag (e.g. v0.4.0)")
	f.BoolVar(&checkOnly, "check", false, "only check whether a newer version is available")
	f.BoolVar(&force, "force", false, "reinstall even if already on the target version or running a dev build")
	f.StringVar(&repoURL, "repo", "", "override GitHub repository URL")
	_ = f.MarkHidden("repo")
	return cmd
}
