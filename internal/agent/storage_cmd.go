package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

const (
	dropInDir  = "serverpulse-agent.service.d"
	dropInFile = "storage.conf"
)

// storageEnv extends editEnv with what `storage init` touches besides the
// config, so tests can use a temp dir instead of /etc/systemd.
type storageEnv struct {
	*editEnv
	systemdDir string
	sameDevice func(path string) (bool, error)
	now        func() time.Time
}

func systemStorageEnv() *storageEnv {
	return &storageEnv{editEnv: systemEditEnv(), systemdDir: "/etc/systemd/system",
		sameDevice: storage.SameDeviceAsRoot, now: time.Now}
}

func newStorageCmd(env *storageEnv) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "storage",
		Short: "Set up and inspect where the agent stores its data (audit, logs, state)",
	}
	var cfgPath string
	cmd.PersistentFlags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")

	var path string
	var noRestart bool
	initCmd := &cobra.Command{
		Use:   "init --path DIR",
		Short: "Move the agent's data to DIR (e.g. a USB drive) and restart",
		Long: `Prepares DIR as the agent's data directory and switches the agent to it:

  1. creates DIR (mode 0700, owned by the serverpulse user) and the
     .serverpulse-storage marker that proves the right drive is mounted
  2. lets the systemd unit write there (ReadWritePaths= drop-in)
  3. sets storage.data_dir, and storage.require_mount when DIR is on another
     drive than /, in agent.yaml
  4. restarts the agent and waits for it to answer

With require_mount, the agent never writes to DIR while the drive is not
mounted (it buffers in RAM instead), so nothing lands on the eMMC.
Existing data in the old data_dir is not moved.`,
		Example: `  sudo serverpulse agent storage init --path /mnt/hdd/serverpulse`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return env.initStorage(cmd, cfgPath, path, noRestart)
		},
	}
	initCmd.Flags().StringVar(&path, "path", "", "data directory, e.g. /mnt/hdd/serverpulse (use a folder on the drive, not the mount point itself)")
	initCmd.Flags().BoolVar(&noRestart, "no-restart", false, "save the config without restarting the agent")

	var output string
	status := &cobra.Command{
		Use:   "status",
		Short: "Show each storage category's location, usage, quota and the storage state",
		Long: `Reads the config and checks the storage locations without writing
anything. Exits with code 7 when the storage is unavailable or broken.`,
		Example: `  sudo serverpulse agent storage status`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadForRead(cfgPath)
			if err != nil {
				return err
			}
			dataDir := os.Getenv("SERVERPULSE_DATA_DIR")
			st := storage.Inspect(storage.FromConfig(cfg.Storage, cfg.NodeID, dataDir))
			out := cmd.OutOrStdout()
			switch output {
			case "json":
				b, err := protojson.MarshalOptions{Multiline: true}.Marshal(st)
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(b))
			case "", "table":
				printStorageStatus(out, st, cfg.Storage.RequireMount)
			default:
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown output %q (table or json)", output))
			}
			switch st.GetState() {
			case pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE, pulsev1.StorageState_STORAGE_STATE_ERROR:
				return exitcode.Wrap(exitcode.Storage, fmt.Errorf("storage %s: %s", storage.StateName(st.GetState()), st.GetMessage()))
			}
			return nil
		},
	}
	status.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")

	var pruneCat, pruneOlder, pruneOut string
	var pruneDry bool
	pruneCmd := &cobra.Command{
		Use:     "prune",
		Short:   "Remove old rotated storage files",
		Example: "  sudo serverpulse agent storage prune --older-than 7d\n  sudo serverpulse agent storage prune --category logs --dry-run",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := loadForRead(cfgPath)
			if err != nil {
				return err
			}
			var older time.Duration
			if pruneOlder != "" {
				d, err := config.ParseDuration(pruneOlder)
				if err != nil {
					return exitcode.Wrap(exitcode.Usage, fmt.Errorf("--older-than: %w", err))
				}
				older = d
			}
			dataDir := os.Getenv("SERVERPULSE_DATA_DIR")
			res, err := storage.Prune(storage.PruneOptions{
				Config:    storage.FromConfig(cfg.Storage, cfg.NodeID, dataDir),
				Category:  pruneCat,
				OlderThan: older,
				DryRun:    pruneDry,
				Now:       env.now,
			})
			if err != nil {
				return exitcode.Wrap(exitcode.Storage, err)
			}
			out := cmd.OutOrStdout()
			switch pruneOut {
			case "json":
				return json.NewEncoder(out).Encode(res)
			case "", "table":
				if len(res.Files) == 0 {
					fmt.Fprintln(out, "nothing to prune")
					return nil
				}
				verb := "Removed"
				if res.DryRun {
					verb = "Would remove"
				}
				for _, f := range res.Files {
					fmt.Fprintf(out, "%s\t%d B\t%s\n", f.Category, f.Size, f.Path)
				}
				fmt.Fprintf(out, "%s %d file(s), %d bytes\n", verb, len(res.Files), res.TotalBytes)
				return nil
			default:
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown output %q (table or json)", pruneOut))
			}
		},
	}
	pruneCmd.Flags().StringVar(&pruneCat, "category", "", "category to prune (audit, logs, history)")
	pruneCmd.Flags().StringVar(&pruneOlder, "older-than", "", "only remove rotated files older than this duration (e.g. 7d, 24h)")
	pruneCmd.Flags().BoolVar(&pruneDry, "dry-run", false, "show what would be removed without deleting files")
	pruneCmd.Flags().StringVarP(&pruneOut, "output", "o", "table", "output format: table or json")

	var migrateTo string
	migrateCmd := &cobra.Command{
		Use:     "migrate --to DIR",
		Short:   "Copy existing storage data to a new directory and verify checksums",
		Example: "  sudo serverpulse agent storage migrate --to /mnt/hdd/serverpulse",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if migrateTo == "" {
				return exitcode.Wrap(exitcode.Usage, errors.New("--to is required, e.g. --to /mnt/hdd/serverpulse"))
			}
			cfg, err := loadForRead(cfgPath)
			if err != nil {
				return err
			}
			fromDir := cfg.Storage.DataDir
			if envDir := os.Getenv("SERVERPULSE_DATA_DIR"); envDir != "" {
				fromDir = envDir
			}
			res, err := storage.Migrate(storage.MigrateOptions{FromDir: fromDir, ToDir: migrateTo})
			if err != nil {
				return exitcode.Wrap(exitcode.Storage, err)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Copied %d file(s) (%d bytes) from %s to %s (SHA-256 verified).\n",
				res.FilesCopied, res.BytesCopied, res.FromDir, res.ToDir)
			fmt.Fprintf(out, "\nNext steps:\n")
			fmt.Fprintf(out, "  1. sudo serverpulse agent storage init --path %s\n", res.ToDir)
			fmt.Fprintf(out, "     (or update storage.data_dir in %s and restart serverpulse-agent)\n", cfgPath)
			return nil
		},
	}
	migrateCmd.Flags().StringVar(&migrateTo, "to", "", "destination directory for storage data")

	cmd.AddCommand(initCmd, status, pruneCmd, migrateCmd)
	return cmd
}

func (env *storageEnv) initStorage(cmd *cobra.Command, cfgPath, path string, noRestart bool) error {
	out := cmd.OutOrStdout()
	if path == "" {
		return exitcode.Wrap(exitcode.Usage, errors.New("--path is required, e.g. --path /mnt/hdd/serverpulse"))
	}
	if !strings.HasPrefix(path, "/") && !filepath.IsAbs(path) {
		return exitcode.Wrap(exitcode.Usage, fmt.Errorf("--path %q must be an absolute path", path))
	}
	path = filepath.ToSlash(filepath.Clean(path))
	if path == "/" {
		return exitcode.Wrap(exitcode.Usage, errors.New("--path / is not allowed; use a folder such as /mnt/hdd/serverpulse"))
	}
	if err := env.requireRoot(); err != nil {
		return err
	}
	cur, err := loadForRead(cfgPath)
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "==> Preparing %s\n", path)
	created, err := storage.Prepare(path, cur.NodeID, env.now())
	if err != nil {
		return exitcode.Wrap(exitcode.Storage, fmt.Errorf("prepare %s: %w", path, err))
	}
	if created {
		fmt.Fprintf(out, "    created the %s marker\n", storage.MarkerFile)
	} else {
		fmt.Fprintf(out, "    %s marker already present; kept\n", storage.MarkerFile)
	}
	// Only the directory and the marker: chown -R on a folder the user
	// pointed at could change a whole drive.
	if _, err := env.run("chown", serviceUser+":"+serviceUser, path, filepath.ToSlash(filepath.Join(path, storage.MarkerFile))); err != nil {
		return err
	}

	same, err := env.sameDevice(path)
	if err != nil {
		return exitcode.Wrap(exitcode.Storage, err)
	}
	requireMount := !same
	if same {
		fmt.Fprintf(out, "    note: %s is on the root filesystem (eMMC), so require_mount stays off.\n"+
			"    To use an external drive, mount it first and run this again.\n", path)
	} else {
		fmt.Fprintln(out, "    on a separate drive: require_mount on (no writes while it is not mounted)")
	}

	if !strings.HasPrefix(path+"/", stateDir+"/") {
		dir := filepath.Join(env.systemdDir, dropInDir)
		fmt.Fprintf(out, "==> Allowing the service to write there (%s)\n", filepath.ToSlash(filepath.Join(dir, dropInFile)))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		// "-" keeps the unit starting while the path is missing; the mount
		// guard handles that case.
		unit := fmt.Sprintf("# Written by `serverpulse agent storage init`.\n[Service]\nReadWritePaths=-%s\n", path)
		if err := os.WriteFile(filepath.Join(dir, dropInFile), []byte(unit), 0o644); err != nil {
			return err
		}
		if _, err := env.run("systemctl", "daemon-reload"); err != nil {
			return err
		}
	}

	fmt.Fprintf(out, "==> Setting storage.data_dir in %s\n", cfgPath)
	cfg, err := env.edit(cfgPath, func(raw []byte) ([]byte, error) {
		return config.SetStorageDataDir(raw, path, requireMount)
	})
	if err != nil {
		return err
	}
	if old := cur.Storage.DataDir; old != path {
		if entries, err := os.ReadDir(old); err == nil && len(entries) > 0 {
			fmt.Fprintf(out, "    the old data in %s was not moved. To keep it, before the restart run:\n      sudo cp -a %s/. %s/\n", old, old, path)
		}
	}
	if err := env.restart(cmd, cfg, noRestart); err != nil {
		return err
	}
	fmt.Fprintln(out, "\nDone. Check it with: sudo serverpulse agent storage status")
	return nil
}

func printStorageStatus(w io.Writer, st *pulsev1.StorageStatus, requireMount bool) {
	fmt.Fprintf(w, "Data dir:   %s", st.GetDataDir())
	if requireMount {
		fmt.Fprint(w, "  (require_mount)")
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "State:      %s", storage.StateName(st.GetState()))
	if msg := st.GetMessage(); msg != "" {
		fmt.Fprintf(w, " — %s", msg)
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "Used:       %s of %s quota\n", humanSize(st.GetUsedBytes()), humanSize(st.GetQuotaBytes()))
	if st.GetFsTotalBytes() > 0 {
		fmt.Fprintf(w, "Filesystem: %s free of %s\n", humanSize(st.GetFsFreeBytes()), humanSize(st.GetFsTotalBytes()))
	}
	fmt.Fprintln(w)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "CATEGORY\tENABLED\tUSED\tQUOTA\tPATH")
	for _, c := range st.GetCategories() {
		enabled, used, quota := "no", "-", "-"
		if c.GetEnabled() {
			enabled, used = "yes", humanSize(c.GetUsedBytes())
			quota = "total"
			if c.GetQuotaBytes() > 0 {
				quota = humanSize(c.GetQuotaBytes())
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", c.GetName(), enabled, used, quota, c.GetPath())
	}
	tw.Flush()
}

func humanSize(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %siB", float64(b)/float64(div), "KMGTPE"[exp:exp+1])
}
