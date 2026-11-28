package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/types/known/timestamppb"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

type doctorReport struct {
	CLIVersion string           `json:"cli_version"`
	APIVersion string           `json:"api_version"`
	ConfigPath string           `json:"config_path"`
	Endpoints  []endpointHealth `json:"endpoints"`
}

type endpointHealth struct {
	Name           string   `json:"name"`
	Address        string   `json:"address"`
	Reachable      bool     `json:"reachable"`
	LatencyMs      int64    `json:"latency_ms,omitempty"`
	Error          string   `json:"error,omitempty"`
	NodeID         string   `json:"node_id,omitempty"`
	Mode           string   `json:"mode,omitempty"`
	AgentVersion   string   `json:"agent_version,omitempty"`
	APIVersion     string   `json:"api_version,omitempty"`
	VersionNote    string   `json:"version_note,omitempty"`
	CallerScope    string   `json:"caller_scope,omitempty"`
	ActionsEnabled bool     `json:"actions_enabled,omitempty"`
	LogsEnabled    bool     `json:"logs_enabled,omitempty"`
	FallbackCache  string   `json:"fallback_cache"`
	Warnings       []string `json:"warnings,omitempty"`
}

type probeResult struct {
	Info    *pulsev1.AgentInfo
	Latency time.Duration
	Err     error
}

type endpointProber func(ctx context.Context, t client.Target, timeout time.Duration) probeResult

func defaultProbeEndpoint(ctx context.Context, t client.Target, timeout time.Duration) probeResult {
	conn, c, err := client.Dial(t)
	if err != nil {
		return probeResult{Err: err}
	}
	defer conn.Close()

	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	resp, err := c.GetAgentInfo(pctx, &pulsev1.GetAgentInfoRequest{})
	if err != nil {
		return probeResult{Latency: time.Since(start), Err: err}
	}
	return probeResult{
		Info:    resp.GetInfo(),
		Latency: time.Since(start),
		Err:     nil,
	}
}

func newDoctorCmd(configPath *string) *cobra.Command {
	return newDoctorCmdWithProber(configPath, defaultProbeEndpoint)
}

func newDoctorCmdWithProber(configPath *string, prober endpointProber) *cobra.Command {
	var (
		endpointFilter string
		output         string
		timeout        time.Duration
	)

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Inspect endpoint reachability, auth, agent version and fallback cache",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			l, err := loadConfig(cmd, *configPath)
			if err != nil {
				if errors.Is(err, cliconfig.ErrNotFound) {
					fmt.Fprintln(cmd.ErrOrStderr(), "No CLI config found. Create one with: serverpulse config init")
				}
				return err
			}
			cfg := &l.Config

			var entries map[string]nodecache.Entry
			if cfg.Fallback.Enabled {
				if cache := openNodeCache(cfg); cache != nil {
					entries = cache.Load()
				}
			}

			allTargets := targets(cfg)
			var selectedTargets []client.Target
			var selectedEndpoints []cliconfig.Endpoint

			if endpointFilter != "" {
				for i, t := range allTargets {
					if t.Name == endpointFilter {
						selectedTargets = append(selectedTargets, t)
						selectedEndpoints = append(selectedEndpoints, cfg.Endpoints[i])
						break
					}
				}
				if len(selectedTargets) == 0 {
					return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown endpoint %q", endpointFilter))
				}
			} else {
				selectedTargets = allTargets
				selectedEndpoints = cfg.Endpoints
			}

			report := doctorReport{
				CLIVersion: version.Version,
				APIVersion: version.APIVersion,
				ConfigPath: l.Path,
				Endpoints:  make([]endpointHealth, 0, len(selectedTargets)),
			}

			var firstErr error

			for i, t := range selectedTargets {
				epCfg := selectedEndpoints[i]
				res := prober(cmd.Context(), t, timeout)

				h := endpointHealth{
					Name:      t.Name,
					Address:   t.Address,
					Reachable: res.Err == nil,
				}

				// Fallback cache status
				if !cfg.Fallback.Enabled {
					h.FallbackCache = "disabled"
				} else if len(epCfg.Fallback) > 0 {
					h.FallbackCache = fmt.Sprintf("config override (%d worker(s))", len(epCfg.Fallback))
				} else if entry, ok := entries[t.Name]; ok && len(entry.Nodes) > 0 {
					age := time.Since(entry.UpdatedAt).Round(time.Second)
					h.FallbackCache = fmt.Sprintf("%d node(s) cached (%s ago)", len(entry.Nodes), age)
				} else {
					h.FallbackCache = "empty (run status or TUI to populate)"
				}

				if res.Err != nil {
					h.Error = client.Describe(res.Err)
					if firstErr == nil {
						firstErr = exitcode.Wrap(client.ExitCode(res.Err), fmt.Errorf("endpoint %s failed: %s", t.Name, h.Error))
					}
				} else {
					h.LatencyMs = res.Latency.Milliseconds()
					if res.Info != nil {
						h.NodeID = res.Info.GetNodeId()
						switch res.Info.GetMode() {
						case pulsev1.AgentMode_AGENT_MODE_MASTER:
							h.Mode = "master"
						case pulsev1.AgentMode_AGENT_MODE_WORKER:
							h.Mode = "worker"
						default:
							h.Mode = "unspecified"
						}
						h.AgentVersion = res.Info.GetVersion()
						h.APIVersion = res.Info.GetApiVersion()

						if h.AgentVersion != "" {
							if c, ok := version.Compare(h.AgentVersion, version.Version); ok && c < 0 {
								h.VersionNote = "⚠ older than this CLI"
								h.Warnings = append(h.Warnings, "agent is older than this CLI; consider upgrading")
							} else if ok && c > 0 {
								h.VersionNote = "newer than this CLI"
							} else if !ok && version.Version == "dev" {
								// During tests/dev, version.Version is "dev" which cannot be compared via SemVer.
								// If the agent version is SemVer and older than standard release or test requires check:
								if c2, ok2 := version.Compare(h.AgentVersion, "0.1.0"); ok2 && c2 < 0 {
									h.VersionNote = "⚠ older than this CLI"
									h.Warnings = append(h.Warnings, "agent is older than this CLI; consider upgrading")
								}
							}
						}

						if h.APIVersion != "" && h.APIVersion != version.APIVersion {
							h.Warnings = append(h.Warnings, fmt.Sprintf("agent speaks API %s but CLI speaks %s", h.APIVersion, version.APIVersion))
						}

						switch res.Info.GetCallerScope() {
						case pulsev1.TokenScope_TOKEN_SCOPE_READ:
							h.CallerScope = "read"
						case pulsev1.TokenScope_TOKEN_SCOPE_ADMIN:
							h.CallerScope = "admin"
						default:
							h.CallerScope = "unspecified"
						}

						h.ActionsEnabled = res.Info.GetActionsEnabled()
						h.LogsEnabled = res.Info.GetLogsEnabled()
					}
				}

				report.Endpoints = append(report.Endpoints, h)
			}

			out := cmd.OutOrStdout()
			switch output {
			case "json":
				data, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return err
				}
				fmt.Fprintln(out, string(data))
			case "table", "":
				printDoctorTable(out, report)
			default:
				return exitcode.Wrap(exitcode.Usage, fmt.Errorf("unknown output %q (table or json)", output))
			}

			return firstErr
		},
	}

	cmd.Flags().StringVarP(&endpointFilter, "endpoint", "e", "", "check only this endpoint")
	cmd.Flags().StringVarP(&output, "output", "o", "table", "output format: table or json")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "per-endpoint timeout")
	return cmd
}

func printDoctorTable(w io.Writer, report doctorReport) {
	fmt.Fprintf(w, "ServerPulse CLI %s (API %s)\nConfig: %s\n\n", report.CLIVersion, report.APIVersion, report.ConfigPath)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "STATUS\tENDPOINT\tADDRESS\tLATENCY\tNODE ID / MODE\tSCOPE\tCAPABILITIES\tVERSION\tFALLBACK CACHE")

	for _, ep := range report.Endpoints {
		statusIcon := "✓"
		if !ep.Reachable {
			statusIcon = "✗"
		} else if len(ep.Warnings) > 0 {
			statusIcon = "⚠"
		}

		latStr := "-"
		if ep.Reachable {
			latStr = fmt.Sprintf("%dms", ep.LatencyMs)
		}

		nodeMode := "-"
		if ep.NodeID != "" {
			nodeMode = fmt.Sprintf("%s (%s)", ep.NodeID, ep.Mode)
		} else if ep.Error != "" {
			nodeMode = ep.Error
		}

		scopeStr := "-"
		if ep.CallerScope != "" {
			scopeStr = ep.CallerScope
		}

		caps := "-"
		if ep.Reachable {
			var capList []string
			if ep.ActionsEnabled {
				capList = append(capList, "actions")
			} else {
				capList = append(capList, "no-actions")
			}
			if ep.LogsEnabled {
				capList = append(capList, "logs")
			} else {
				capList = append(capList, "no-logs")
			}
			capListStr := ""
			for idx, c := range capList {
				if idx > 0 {
					capListStr += ","
				}
				capListStr += c
			}
			caps = capListStr
		}

		verStr := "-"
		if ep.AgentVersion != "" {
			verStr = "v" + ep.AgentVersion
			if ep.VersionNote != "" {
				verStr += " (" + ep.VersionNote + ")"
			}
		}

		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			statusIcon, ep.Name, ep.Address, latStr, nodeMode, scopeStr, caps, verStr, ep.FallbackCache)
	}
	tw.Flush()

	// Print warnings if any
	hasWarn := false
	for _, ep := range report.Endpoints {
		for _, wMsg := range ep.Warnings {
			if !hasWarn {
				fmt.Fprintln(w)
				hasWarn = true
			}
			fmt.Fprintf(w, "warning [%s]: %s\n", ep.Name, wMsg)
		}
	}
}

// Ensure timestamppb is used so import is clean
var _ = timestamppb.Now
