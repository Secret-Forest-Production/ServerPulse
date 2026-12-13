package agent

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/upgrade"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

type agentUpgradeEnv struct {
	repoURL        string
	httpClient     *http.Client
	currentVersion string
	goos           string
	goarch         string
	requireRoot    func() error
	runInstall     func(binPath string, args []string, stdout, stderr io.Writer) error
}

func systemAgentUpgradeEnv() agentUpgradeEnv {
	return agentUpgradeEnv{
		repoURL:        upgrade.DefaultRepoURL,
		currentVersion: version.Version,
		goos:           runtime.GOOS,
		goarch:         runtime.GOARCH,
		requireRoot:    requireLinuxRoot,
		runInstall: func(binPath string, args []string, stdout, stderr io.Writer) error {
			cmd := exec.Command(binPath, args...)
			cmd.Stdout = stdout
			cmd.Stderr = stderr
			return cmd.Run()
		},
	}
}

func newAgentUpgradeCmd(env agentUpgradeEnv) *cobra.Command {
	var (
		targetVer string
		checkOnly bool
		dryRun    bool
		force     bool
		cfgPath   string
		binPath   string
		noStart   bool
		repoURL   string
	)
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Download the latest release from GitHub and upgrade this agent node",
		Long: `Checks GitHub Releases for a newer ServerPulse binary matching this node's
architecture, verifies its SHA-256 checksum, and runs the new binary's
"agent install --yes" so the binary, systemd unit, and running service are
updated while keeping /etc/serverpulse/agent.yaml intact.`,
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
				GOOS:           env.goos,
				GOARCH:         env.goarch,
				Force:          force,
			}
			plan, err := upgrade.Resolve(cmd.Context(), opts)
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			if checkOnly {
				if plan.UpToDate {
					fmt.Fprintf(out, "ServerPulse agent is up to date (%s).\n", plan.CurrentVersion)
					return nil
				}
				fmt.Fprintf(out, "Agent update available: %s -> %s (%s)\n", plan.CurrentVersion, plan.TargetVersion, plan.AssetName)
				return nil
			}

			if !dryRun && env.requireRoot != nil {
				if err := env.requireRoot(); err != nil {
					return err
				}
			}

			if plan.UpToDate {
				fmt.Fprintf(out, "ServerPulse agent is already up to date (%s).\n", plan.CurrentVersion)
				return nil
			}
			if plan.CurrentVersion == "dev" && !force && targetVer == "" {
				return exitcode.Wrap(exitcode.Usage, errors.New("current build is \"dev\"; pass --force or --version <tag> to upgrade"))
			}

			installArgs := []string{
				"agent", "install", "--yes",
				"--config", cfgPath,
				"--bin", binPath,
			}
			if noStart {
				installArgs = append(installArgs, "--no-start")
			}

			if dryRun {
				fmt.Fprintf(out, "[dry-run] would download %s from %s, verify SHA-256, and run: <new-binary> %s\n",
					plan.TargetVersion, plan.AssetURL, strings.Join(installArgs, " "))
				return nil
			}

			tmpDir, err := os.MkdirTemp("", "serverpulse-agent-upgrade-*")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmpDir)

			goos := env.goos
			if goos == "" {
				goos = runtime.GOOS
			}
			tmpBin := filepath.Join(tmpDir, upgrade.BinaryName(goos))
			fmt.Fprintf(out, "Downloading %s (%s)...\n", plan.TargetVersion, plan.AssetName)
			if err := upgrade.DownloadBinary(cmd.Context(), opts, plan, tmpBin); err != nil {
				return err
			}

			fmt.Fprintf(out, "Running %s installer...\n", plan.TargetVersion)
			if err := env.runInstall(tmpBin, installArgs, out, cmd.ErrOrStderr()); err != nil {
				return err
			}
			fmt.Fprintf(out, "Agent upgraded: %s -> %s\n", plan.CurrentVersion, plan.TargetVersion)
			return nil
		},
	}

	f := cmd.Flags()
	f.StringVar(&targetVer, "version", "", "install a specific release tag (e.g. v0.4.0)")
	f.BoolVar(&checkOnly, "check", false, "only check whether a newer version is available")
	f.BoolVar(&dryRun, "dry-run", false, "show what would be downloaded and installed without making changes")
	f.BoolVar(&force, "force", false, "reinstall even if already on the target version or running a dev build")
	f.StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file path")
	f.StringVar(&binPath, "bin", defaultBinPath, "installed binary path")
	f.BoolVar(&noStart, "no-start", false, "pass --no-start to agent install")
	f.StringVar(&repoURL, "repo", "", "override GitHub repository URL")
	_ = f.MarkHidden("repo")
	return cmd
}
