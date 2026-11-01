package cli

import (
	"bytes"
	"strings"
	"testing"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

func nodeWithVersion(id, v string) *pulsev1.NodeSnapshot {
	n := &pulsev1.NodeSnapshot{NodeId: id}
	if v != "" {
		n.Host = &pulsev1.HostInfo{AgentVersion: v}
	}
	return n
}

func TestReportVersions(t *testing.T) {
	results := []statusResult{
		{via: "home", snap: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{
			nodeWithVersion("stb-1", "v0.2.0"),
			nodeWithVersion("stb-3", "v0.1.0-16-gdaef461"),
			nodeWithVersion("stb-2", ""),
		}}},
		{via: "vps", snap: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{nodeWithVersion("vps", "v0.3.0")}}},
	}
	var out, stderr bytes.Buffer
	reportVersions(&out, &stderr, "v0.2.0", "v1", results, map[string]string{"home": "v1", "vps": "v2"})

	rows := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n")[1:] {
		rows[strings.Fields(l)[0]] = l
	}
	check := func(node string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(rows[node], w) {
				t.Errorf("%s row %q missing %q", node, rows[node], w)
			}
		}
	}
	check("stb-1", "v0.2.0", "home")
	check("stb-3", "v0.1.0-16-gdaef461", "⚠ older than this CLI")
	check("stb-2", " - ")
	check("vps", "v0.3.0", "newer than this CLI")
	if strings.Contains(rows["stb-1"], "older") || strings.Contains(rows["stb-1"], "newer") {
		t.Errorf("same version flagged: %q", rows["stb-1"])
	}

	e := stderr.String()
	if !strings.Contains(e, "Upgrade the flagged nodes") {
		t.Errorf("no upgrade hint: %q", e)
	}
	if !strings.Contains(e, "vps speaks API v2 but this CLI speaks v1") || strings.Contains(e, "home speaks") {
		t.Errorf("api warnings wrong: %q", e)
	}
}

func TestReportVersionsDevBuildNeverFlagged(t *testing.T) {
	results := []statusResult{{via: "home", snap: &pulsev1.ClusterSnapshot{Nodes: []*pulsev1.NodeSnapshot{nodeWithVersion("stb-1", "v0.1.0")}}}}
	var out, stderr bytes.Buffer
	reportVersions(&out, &stderr, "dev", "v1", results, nil)
	if strings.Contains(out.String(), "older") || stderr.Len() != 0 {
		t.Fatalf("dev CLI should not flag agents: %q / %q", out.String(), stderr.String())
	}
}
