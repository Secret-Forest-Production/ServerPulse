package cli

import (
	"bytes"
	"strings"
	"testing"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)


func TestPrintContainersTable(t *testing.T) {
	containers := []*pulsev1.Container{
		{
			Id:         "abcdef1234567890",
			Name:       "immich-server",
			Image:      "ghcr.io/immich:v1.94",
			State:      pulsev1.ContainerState_CONTAINER_STATE_RUNNING,
			StatusText: "Up 27 hours (healthy)",
			Health:     "healthy",
		},
		{
			Id:         "1234567890abcdef",
			Name:       "postgres",
			Image:      "postgres:16-alpine",
			State:      pulsev1.ContainerState_CONTAINER_STATE_EXITED,
			StatusText: "Exited (0) 2 hours ago",
		},
	}

	var buf bytes.Buffer
	printContainersTable(&buf, containers)
	out := buf.String()

	if !strings.Contains(out, "CONTAINER ID  NAME           IMAGE                 STATE    STATUS                  HEALTH") {
		t.Fatalf("unexpected header: %s", out)
	}
	if !strings.Contains(out, "abcdef123456  immich-server  ghcr.io/immich:v1.94  running  Up 27 hours (healthy)   healthy") {
		t.Errorf("container 0 missing or truncated incorrectly: %s", out)
	}
	if !strings.Contains(out, "1234567890ab  postgres       postgres:16-alpine    exited   Exited (0) 2 hours ago  -") {
		t.Errorf("container 1 missing: %s", out)
	}
}
