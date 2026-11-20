package cli

import (
	"bytes"
	"strings"
	"testing"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/cliconfig"
	"github.com/Secret-Forest-Production/serverpulse/internal/nodecache"
)


func TestBuildNodeRows(t *testing.T) {
	cfg := &cliconfig.Config{
		Endpoints: []cliconfig.Endpoint{
			{Name: "home", Address: "stb-1:7443"},
			{Name: "vps", Address: "vps:7443"},
		},
	}
	entries := map[string]nodecache.Entry{
		"home": {
			MasterNodeID: "stb-1",
			Nodes: []nodecache.Node{
				{NodeID: "stb-1", DisplayName: "STB 1 (Master)", DirectAddress: "stb-1:7443"},
				{NodeID: "stb-2", DisplayName: "STB 2", DirectAddress: "stb-2:7443"},
			},
		},
	}
	results := []statusResult{
		{
			via: "home",
			snap: &pulsev1.ClusterSnapshot{
				Nodes: []*pulsev1.NodeSnapshot{
					{
						NodeId:      "stb-1",
						DisplayName: "STB 1 (Master)",
						Status:      pulsev1.NodeStatus_NODE_STATUS_ONLINE,
					},
					{
						NodeId:      "stb-2",
						DisplayName: "STB 2",
						Status:      pulsev1.NodeStatus_NODE_STATUS_STALE,
					},
				},
			},
		},
		{
			via: "vps",
			snap: &pulsev1.ClusterSnapshot{
				Nodes: []*pulsev1.NodeSnapshot{
					{
						NodeId:      "vps",
						DisplayName: "VPS",
						Status:      pulsev1.NodeStatus_NODE_STATUS_ONLINE,
					},
				},
			},
		},
	}

	rows := buildNodeRows(cfg, results, entries)
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(rows))
	}

	if rows[0].NodeID != "stb-1" || rows[0].Address != "stb-1:7443" || rows[0].Status != "online" || rows[0].Via != "home" {
		t.Errorf("row 0 mismatch: %+v", rows[0])
	}
	if rows[1].NodeID != "stb-2" || rows[1].Address != "stb-2:7443" || rows[1].Status != "stale" {
		t.Errorf("row 1 mismatch: %+v", rows[1])
	}
	if rows[2].NodeID != "vps" || rows[2].Address != "vps:7443" || rows[2].Status != "online" || rows[2].Via != "vps" {
		t.Errorf("row 2 mismatch: %+v", rows[2])
	}

	var buf bytes.Buffer
	printNodesTable(&buf, rows)
	out := buf.String()
	if !strings.Contains(out, "NODE   DISPLAY NAME") || !strings.Contains(out, "stb-1  STB 1 (Master)  online  home  stb-1:7443") {
		t.Errorf("unexpected table output:\n%s", out)
	}
}
