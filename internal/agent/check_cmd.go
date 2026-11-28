package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/collector"
	"github.com/Secret-Forest-Production/serverpulse/internal/config"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/netutil"
	"github.com/Secret-Forest-Production/serverpulse/internal/storage"
)

type checkStatus string

const (
	checkOK   checkStatus = "ok"
	checkWarn checkStatus = "warn"
	checkFail checkStatus = "fail"
	checkSkip checkStatus = "skip"
)

type checkItem struct {
	Name   string      `json:"name"`
	Status checkStatus `json:"status"`
	Detail string      `json:"detail"`
}

type checkEnv struct {
	loadConfig     func(path string) (*config.Agent, error)
	statFile       func(path string) (os.FileMode, error)
	tailscaleIP    func() (netip.Addr, error)
	checkDocker    func(ctx context.Context, socket string) (int, error)
	checkTemps     func(ctx context.Context) (float64, bool, error)
	inspectStorage func(opts storage.Options) *pulsev1.StorageStatus
	probeWorker    func(ctx context.Context, addr, token string) (string, error)
}

func defaultStatFile(path string) (os.FileMode, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return fi.Mode(), nil
}

func defaultCheckDocker(ctx context.Context, socket string) (int, error) {
	src, err := collector.NewMobyDockerSource(socket)
	if err != nil {
		return 0, err
	}
	defer src.Close()
	items, err := src.ContainerList(ctx)
	if err != nil {
		return 0, err
	}
	return len(items), nil
}

func defaultCheckTemps(ctx context.Context) (float64, bool, error) {
	src := collector.GopsutilSource{}
	temps, err := src.Temperatures(ctx)
	if err != nil {
		return 0, false, err
	}
	for _, t := range temps {
		if t.Temperature > 0 {
			return t.Temperature, true, nil
		}
	}
	return 0, false, nil
}

func defaultProbeWorker(ctx context.Context, addr, token string) (string, error) {
	t := client.Target{
		Address: addr,
		Token:   token,
	}
	conn, c, err := client.Dial(t)
	if err != nil {
		return "", err
	}
	defer conn.Close()

	resp, err := c.GetAgentInfo(ctx, &pulsev1.GetAgentInfoRequest{})
	if err != nil {
		return "", err
	}
	return resp.GetInfo().GetVersion(), nil
}

func systemCheckEnv() *checkEnv {
	return &checkEnv{
		loadConfig: func(p string) (*config.Agent, error) {
			raw, err := os.ReadFile(p)
			if err != nil {
				return nil, err
			}
			return config.ParseAgent(raw)
		},
		statFile:       defaultStatFile,
		tailscaleIP:    netutil.LocalTailscaleIPv4,
		checkDocker:    defaultCheckDocker,
		checkTemps:     defaultCheckTemps,
		inspectStorage: storage.Inspect,
		probeWorker:    defaultProbeWorker,
	}
}

func newCheckCmd(env *checkEnv) *cobra.Command {
	var (
		cfgPath string
		output  string
		timeout time.Duration
	)

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Run local system diagnostics on this node",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
			defer cancel()

			var items []checkItem
			hasFail := false

			// 1. Config check
			cfg, err := env.loadConfig(cfgPath)
			if err != nil {
				items = append(items, checkItem{
					Name:   "config",
					Status: checkFail,
					Detail: fmt.Sprintf("failed to read config: %v", err),
				})
				printCheckResults(cmd.OutOrStdout(), items, output)
				return exitcode.Wrap(exitcode.Usage, errors.New("config check failed"))
			}

			// Validate config
			if valErr := cfg.Validate(); valErr != nil {
				items = append(items, checkItem{
					Name:   "config",
					Status: checkFail,
					Detail: fmt.Sprintf("invalid config: %v", valErr),
				})
				hasFail = true
			} else {
				detail := fmt.Sprintf("%s (node_id=%s, mode=%s, listen=%s)", cfgPath, cfg.NodeID, cfg.Mode, cfg.Listen)
				if mode, err := env.statFile(cfgPath); err == nil && runtime.GOOS != "windows" {
					if mode.Perm()&0o007 != 0 {
						items = append(items, checkItem{
							Name:   "config",
							Status: checkWarn,
							Detail: fmt.Sprintf("%s - permissions %o too loose (recommend 0600 or 0640)", detail, mode.Perm()),
						})
					} else {
						items = append(items, checkItem{
							Name:   "config",
							Status: checkOK,
							Detail: detail,
						})
					}
				} else {
					items = append(items, checkItem{
						Name:   "config",
						Status: checkOK,
						Detail: detail,
					})
				}
			}

			// 2. Tailscale IP check
			ip, tsErr := env.tailscaleIP()
			if tsErr != nil {
				if cfg.AllowNonTailscaleBind || (!strings.HasPrefix(strings.ToLower(cfg.Listen), "tailscale:") && cfg.Listen != "") {
					items = append(items, checkItem{
						Name:   "tailscale",
						Status: checkWarn,
						Detail: fmt.Sprintf("no Tailscale IP found; using explicit bind (%s)", cfg.Listen),
					})
				} else {
					items = append(items, checkItem{
						Name:   "tailscale",
						Status: checkFail,
						Detail: fmt.Sprintf("no Tailscale IPv4 address found (%v)", tsErr),
					})
					hasFail = true
				}
			} else {
				items = append(items, checkItem{
					Name:   "tailscale",
					Status: checkOK,
					Detail: fmt.Sprintf("detected %s", ip.String()),
				})
			}

			// 3. Docker check
			if cfg.Collector.DisableDocker {
				items = append(items, checkItem{
					Name:   "docker",
					Status: checkSkip,
					Detail: "disabled by config (collector.disable_docker: true)",
				})
			} else {
				count, dErr := env.checkDocker(ctx, cfg.Collector.DockerSocket)
				if dErr != nil {
					items = append(items, checkItem{
						Name:   "docker",
						Status: checkFail,
						Detail: fmt.Sprintf("cannot reach Docker daemon: %v", dErr),
					})
					hasFail = true
				} else {
					items = append(items, checkItem{
						Name:   "docker",
						Status: checkOK,
						Detail: fmt.Sprintf("%d container(s) accessible", count),
					})
				}
			}

			// 4. Temperature sensor check
			temp, hasTemp, tErr := env.checkTemps(ctx)
			if tErr != nil || !hasTemp {
				items = append(items, checkItem{
					Name:   "temperature",
					Status: checkWarn,
					Detail: "no temperature sensor found (normal on VPS/virtual machines)",
				})
			} else {
				items = append(items, checkItem{
					Name:   "temperature",
					Status: checkOK,
					Detail: fmt.Sprintf("%.1f°C", temp),
				})
			}

			// 5. Storage check
			dataDir := os.Getenv("SERVERPULSE_DATA_DIR")
			st := env.inspectStorage(storage.FromConfig(cfg.Storage, cfg.NodeID, dataDir))
			switch st.GetState() {
			case pulsev1.StorageState_STORAGE_STATE_OK:
				freeGB := float64(st.GetFsFreeBytes()) / (1024 * 1024 * 1024)
				items = append(items, checkItem{
					Name:   "storage",
					Status: checkOK,
					Detail: fmt.Sprintf("%s (state OK, %.1f GB free)", st.GetDataDir(), freeGB),
				})
			case pulsev1.StorageState_STORAGE_STATE_LOW_SPACE, pulsev1.StorageState_STORAGE_STATE_QUOTA_REACHED:
				items = append(items, checkItem{
					Name:   "storage",
					Status: checkWarn,
					Detail: fmt.Sprintf("%s (%s: %s)", st.GetDataDir(), storage.StateName(st.GetState()), st.GetMessage()),
				})
			case pulsev1.StorageState_STORAGE_STATE_UNAVAILABLE, pulsev1.StorageState_STORAGE_STATE_ERROR:
				items = append(items, checkItem{
					Name:   "storage",
					Status: checkFail,
					Detail: fmt.Sprintf("%s (%s: %s)", st.GetDataDir(), storage.StateName(st.GetState()), st.GetMessage()),
				})
				hasFail = true
			default:
				items = append(items, checkItem{
					Name:   "storage",
					Status: checkOK,
					Detail: fmt.Sprintf("%s", st.GetDataDir()),
				})
			}

			// 6. Worker reachability (Master mode only)
			if strings.EqualFold(cfg.Mode, "master") {
				for _, w := range cfg.Workers {
					ver, wErr := env.probeWorker(ctx, w.Address, cfg.ClusterClient.Token)
					itemKey := "worker:" + w.NodeID
					if wErr != nil {
						items = append(items, checkItem{
							Name:   itemKey,
							Status: checkFail,
							Detail: fmt.Sprintf("%s unreachable: %s", w.Address, client.Describe(wErr)),
						})
						hasFail = true
					} else {
						items = append(items, checkItem{
							Name:   itemKey,
							Status: checkOK,
							Detail: fmt.Sprintf("%s (v%s)", w.Address, ver),
						})
					}
				}
			}

			printCheckResults(cmd.OutOrStdout(), items, output)

			if hasFail {
				return exitcode.Wrap(exitcode.General, errors.New("one or more checks failed"))
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&cfgPath, "config", config.DefaultAgentPath, "agent config file")
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-check timeout")
	return cmd
}

func printCheckResults(w io.Writer, items []checkItem, output string) {
	if output == "json" {
		b, err := json.MarshalIndent(items, "", "  ")
		if err == nil {
			fmt.Fprintln(w, string(b))
		}
		return
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, item := range items {
		icon := "✓"
		switch item.Status {
		case checkWarn:
			icon = "⚠"
		case checkFail:
			icon = "✗"
		case checkSkip:
			icon = "-"
		}
		fmt.Fprintf(tw, "%s  %-16s\t%s\n", icon, item.Name, item.Detail)
	}
	tw.Flush()
}
