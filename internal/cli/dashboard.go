package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/client"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
	"github.com/Secret-Forest-Production/serverpulse/internal/tui"
	"github.com/Secret-Forest-Production/serverpulse/internal/version"
)

// loadConfig loads the CLI config and prints its warnings to stderr.
func loadConfig(cmd *cobra.Command, path string) (*cliconfig.Loaded, error) {
	l, err := cliconfig.Load(path)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Usage, err)
	}
	for _, w := range l.Warnings {
		fmt.Fprintln(cmd.ErrOrStderr(), "warning:", w)
	}
	return l, nil
}

func targets(cfg *cliconfig.Config) []client.Target {
	out := make([]client.Target, 0, len(cfg.Endpoints))
	for _, ep := range cfg.Endpoints {
		out = append(out, client.Target{
			Name:        ep.Name,
			Address:     ep.Address,
			Token:       cfg.TokenFor(ep),
			Compression: ep.Compression,
		})
	}
	return out
}

// openNodeCache returns the node directory cache (PRD §6.3), or nil when no
// cache directory can be determined; fallback then relies on the config.
func openNodeCache(cfg *cliconfig.Config) *nodecache.Cache {
	path, err := nodecache.DefaultPath(cfg.DataDir)
	if err != nil {
		return nil
	}
	return nodecache.New(path)
}

// fallbackSeed returns an endpoint's manual worker list (config), its
// cached directory, and the cached master node_id.
func fallbackSeed(ep cliconfig.Endpoint, entries map[string]nodecache.Entry) (override, cached []client.Worker, master string) {
	for _, f := range ep.Fallback {
		override = append(override, client.Worker{NodeID: f.NodeID, Address: f.Address})
	}
	e := entries[ep.Name]
	for _, n := range e.Nodes {
		cached = append(cached, client.Worker{NodeID: n.NodeID, Address: n.DirectAddress})
	}
	return override, cached, e.MasterNodeID
}

func cacheEntry(ev client.NodesEvent, now time.Time) nodecache.Entry {
	e := nodecache.Entry{MasterNodeID: ev.MasterNodeID, UpdatedAt: now.UTC()}
	for _, r := range ev.Nodes {
		e.Nodes = append(e.Nodes, nodecache.Node{NodeID: r.GetNodeId(), DisplayName: r.GetDisplayName(), DirectAddress: r.GetDirectAddress()})
	}
	return e
}

// runDashboard opens the TUI: one self-reconnecting watcher per endpoint,
// all feeding the fallback controller, which forwards their events (plus
// its own) to the channel the model reads from.
func runDashboard(cmd *cobra.Command, configPath string, noFallback bool) error {
	l, err := loadConfig(cmd, configPath)
	if err != nil {
		if errors.Is(err, cliconfig.ErrNotFound) {
			fmt.Fprintln(cmd.ErrOrStderr(), "No CLI config yet. Create one with:\n\n  serverpulse config init")
		}
		return err
	}
	cfg := &l.Config

	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()

	cache := openNodeCache(cfg)
	var entries map[string]nodecache.Entry
	if cache != nil {
		entries = cache.Load()
	}
	all := targets(cfg)
	dir := newDirectory(all)
	fbEndpoints := make([]client.FallbackEndpoint, len(all))
	for i, t := range all {
		override, cached, master := fallbackSeed(cfg.Endpoints[i], entries)
		fbEndpoints[i] = client.FallbackEndpoint{Target: t, Override: override, Cached: cached, CachedMaster: master}
		dir.seed(t.Name, override, cached)
	}
	fb := client.NewFallback(client.FallbackOptions{
		Enabled:          cfg.Fallback.Enabled && !noFallback,
		After:            cfg.Fallback.After.D(),
		RecoverSnapshots: cfg.Fallback.RecoverSnapshots,
		Interval:         cfg.UI.RefreshInterval.D(),
		Endpoints:        fbEndpoints,
		OnNodes: func(ev client.NodesEvent) {
			dir.learn(ev.Endpoint, client.WorkersFromRefs(ev.Nodes))
			// Best effort: the TUI owns the terminal, so a write error has
			// nowhere useful to go, and the cache only matters next time.
			if cache != nil {
				_ = cache.Put(ev.Endpoint, cacheEntry(ev, time.Now()))
			}
		},
	})

	events := make(chan any, 64)
	var watchers []*client.Watcher
	var names []string
	for _, t := range all {
		w, err := client.NewWatcher(t, cfg.UI.RefreshInterval.D(), fb.In())
		if err != nil {
			return fmt.Errorf("endpoint %s: %w", t.Name, err)
		}
		watchers = append(watchers, w)
		names = append(names, t.Name)
		go w.Run(ctx)
	}
	go fb.Run(ctx, events)

	model := tui.New(tui.Options{
		Endpoints:      names,
		NodeOrder:      cfg.UI.NodeOrder,
		StaleAfter:     3 * cfg.UI.RefreshInterval.D(),
		OfflineAfter:   30 * time.Second,
		ConfigPath:     l.Path,
		Events:         events,
		Act:            actFunc(dir),
		ConfirmActions: cfg.UI.ConfirmActions,
		Logs:           logsFunc(dir),
		LogBufferLines: cfg.UI.LogBufferLines,
		LogTail:        uint32(max(cfg.UI.LogDefaultTail, 0)),
		CLIVersion:     version.Version,
		APIVersion:     version.APIVersion,
		Reconnect: func() {
			for _, w := range watchers {
				w.Reconnect()
			}
			fb.Reconnect() // direct watchers, if any are running

		},
	})
	_, err = tea.NewProgram(model, tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
