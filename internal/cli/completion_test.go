package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestCompletionCommands(t *testing.T) {
	shells := []string{"bash", "zsh", "fish", "powershell"}
	for _, sh := range shells {
		t.Run(sh, func(t *testing.T) {
			root := NewRoot()
			var buf bytes.Buffer
			root.SetOut(&buf)
			root.SetArgs([]string{"completion", sh})
			if err := root.Execute(); err != nil {
				t.Fatalf("completion %s: %v", sh, err)
			}
			if strings.TrimSpace(buf.String()) == "" {
				t.Fatalf("completion %s produced empty output", sh)
			}
		})
	}
}

func TestCompletionInvalidShell(t *testing.T) {
	root := NewRoot()
	root.SetArgs([]string{"completion", "cmd"})
	if err := root.Execute(); err == nil {
		t.Fatal("expected error for unsupported shell")
	}
}
