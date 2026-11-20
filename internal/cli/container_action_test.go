package cli

import (
	"bytes"
	"strings"
	"testing"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
	"github.com/Secret-Forest-Production/serverpulse/internal/exitcode"
)

func TestParseNodeContainer(t *testing.T) {
	tests := []struct {
		input     string
		wantNode  string
		wantCont  string
		wantError bool
	}{
		{"stb-1/immich", "stb-1", "immich", false},
		{"stb-1/abcdef12", "stb-1", "abcdef12", false},
		{"stb-1/my/container", "stb-1", "my/container", false},
		{"stb-1", "", "", true},
		{"/immich", "", "", true},
		{"stb-1/", "", "", true},
		{"", "", "", true},
	}

	for _, tt := range tests {
		node, cont, err := parseNodeContainer(tt.input)
		if tt.wantError {
			if err == nil {
				t.Errorf("parseNodeContainer(%q) expected error, got nil", tt.input)
			}
			continue
		}
		if err != nil {
			t.Errorf("parseNodeContainer(%q) unexpected error: %v", tt.input, err)
			continue
		}
		if node != tt.wantNode || cont != tt.wantCont {
			t.Errorf("parseNodeContainer(%q) = (%q, %q), want (%q, %q)", tt.input, node, cont, tt.wantNode, tt.wantCont)
		}
	}
}

func TestStopRequiresConfirmationNonTTY(t *testing.T) {
	configPath := ""
	cmd := newActionCmd(&configPath, pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP)
	var in bytes.Buffer
	var out, errOut bytes.Buffer
	cmd.SetIn(&in)
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs([]string{"stb-1/immich"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error for non-TTY stop without --yes, got nil")
	}
	if exitcode.Of(err) != exitcode.Usage {
		t.Fatalf("expected exitcode.Usage (%d), got %d", exitcode.Usage, exitcode.Of(err))
	}
	if !strings.Contains(err.Error(), "stdin is not a terminal") {
		t.Fatalf("unexpected error message: %v", err)
	}
}

func TestActionVerb(t *testing.T) {
	if got := actionVerb(pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_START); got != "start" {
		t.Errorf("want start, got %s", got)
	}
	if got := actionVerb(pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_STOP); got != "stop" {
		t.Errorf("want stop, got %s", got)
	}
	if got := actionVerb(pulsev1.ContainerActionType_CONTAINER_ACTION_TYPE_RESTART); got != "restart" {
		t.Errorf("want restart, got %s", got)
	}
}
