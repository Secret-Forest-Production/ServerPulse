package termsafe

import (
	"strings"
	"testing"
)

func TestSanitize(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"plain", "hello world", "hello world"},
		{"unicode", "héllo ✓ 日本", "héllo ✓ 日本"},
		{"sgr kept with reset", "\x1b[1;31merror\x1b[0m done", "\x1b[1;31merror\x1b[0m done\x1b[0m"},
		{"sgr 256 color", "\x1b[38;5;208mx", "\x1b[38;5;208mx\x1b[0m"},
		{"cursor movement", "a\x1b[2Jb\x1b[10;10Hc", "abc"},
		{"private mode", "a\x1b[?1049hb", "ab"},
		{"osc title bel", "a\x1b]0;pwned\x07b", "ab"},
		{"osc 52 clipboard st", "a\x1b]52;c;ZXZpbA==\x1b\\b", "ab"},
		{"osc hyperlink", "\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\", "link"},
		{"dcs", "a\x1bPq#0;2;0;0;0\x1b\\b", "ab"},
		{"apc", "a\x1b_payload\x1b\\b", "ab"},
		{"two byte escape", "a\x1bcb\x1b7c", "abc"},
		{"charset designation", "a\x1b(Bb", "ab"},
		{"unterminated osc", "a\x1b]0;never ends", "a"},
		{"lone esc", "a\x1b", "a"},
		{"c0 controls", "a\rb\bc\ad\x00e\x7ff", "abcdef"},
		{"c1 csi", "a\u009b2Jb", "ab"},
		{"c1 osc", "a\u009d0;t\u009cb", "ab"},
		{"other c1", "a\u0085b", "ab"},
		{"tab expansion", "a\tbc\td", "a   bc  d"},
		{"sgr with params from colon", "\x1b[38:2:1:2:3mx", "\x1b[38:2:1:2:3mx\x1b[0m"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Sanitize(c.in); got != c.want {
				t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// No output may contain an escape that is not a complete SGR sequence.
func TestSanitizeLeavesOnlySGR(t *testing.T) {
	inputs := []string{
		"\x1b[31m\x1b]0;x\x07\x1b[K\x1b[2;3r",
		strings.Repeat("\x1b[", 50),
		"\x1b[1;2;3;4;5;6;7;8;9;0;1;2;3m",
		"\x1b\x1b\x1b[m",
	}
	for _, in := range inputs {
		out := Sanitize(in)
		for i := 0; i < len(out); i++ {
			if out[i] != esc {
				continue
			}
			n, sgr := escape(out[i:])
			if !sgr {
				t.Fatalf("Sanitize(%q) = %q keeps non-SGR escape at %d", in, out, i)
			}
			i += n - 1
		}
	}
}
