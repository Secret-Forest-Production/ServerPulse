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
	"github.com/Secret-Forest-Production/serverpulse/internal/tui"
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

// runDashboard opens the TUI: one self-reconnecting watcher per endpoint
// feeding a shared event channel the model reads from.
func runDashboard(cmd *cobra.Command, configPath string) error {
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

	events := make(chan any, 64)
	var watchers []*client.Watcher
	var names []string
	for _, t := range targets(cfg) {
		w, err := client.NewWatcher(t, cfg.UI.RefreshInterval.D(), events)
		if err != nil {
			return fmt.Errorf("endpoint %s: %w", t.Name, err)
		}
		watchers = append(watchers, w)
		names = append(names, t.Name)
		go w.Run(ctx)
	}

	model := tui.New(tui.Options{
		Endpoints:    names,
		NodeOrder:    cfg.UI.NodeOrder,
		StaleAfter:   3 * cfg.UI.RefreshInterval.D(),
		OfflineAfter: 30 * time.Second,
		ConfigPath:   l.Path,
		Events:       events,
		Reconnect: func() {
			for _, w := range watchers {
				w.Reconnect()
			}
		},
	})
	_, err = tea.NewProgram(model, tea.WithContext(ctx)).Run()
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
