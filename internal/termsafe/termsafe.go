// Package termsafe makes untrusted text (container log lines) safe to print
// to a terminal (SEC-11, PRD §6.4). Only SGR sequences (colors and text
// style) survive; everything else that a terminal would interpret is
// removed: cursor movement, screen clearing, OSC (window title, OSC 52
// clipboard, hyperlinks), DCS/APC/PM/SOS strings, C1 controls, and C0
// controls other than tab.
package termsafe

import (
	"strings"
	"unicode/utf8"
)

const (
	esc = 0x1b
	bel = 0x07
)

// TabWidth is the tab stop used when expanding tabs, which a TUI cannot
// leave in place because their width depends on the column.
const TabWidth = 4

// Sanitize returns s with every non-SGR control sequence removed and tabs
// expanded. If s keeps any SGR sequence, a reset is appended so styling
// cannot leak into whatever is drawn after it.
func Sanitize(s string) string {
	if isPlain(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	col := 0 // for tab stops; counts runes, which is close enough
	styled := false

	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == esc:
			n, sgr := escape(s[i:])
			if sgr {
				b.WriteString(s[i : i+n])
				styled = true
			}
			i += n
		case c == '\t':
			spaces := TabWidth - col%TabWidth
			b.WriteString(strings.Repeat(" ", spaces))
			col += spaces
			i++
		case c < 0x20 || c == 0x7f:
			i++ // other C0 controls and DEL: \r, \b, \a, …
		case c < utf8.RuneSelf:
			b.WriteByte(c)
			col++
			i++
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			switch {
			case r == 0x9b: // C1 CSI: same as ESC [
				i += size + csiLen(s[i+size:])
			case r == 0x9d || r == 0x90 || r == 0x98 || r == 0x9e || r == 0x9f: // C1 OSC, DCS, SOS, PM, APC
				i += size + stringLen(s[i+size:])
			case r >= 0x80 && r <= 0x9f: // other C1 controls
				i += size
			default:
				b.WriteString(s[i : i+size])
				col++
				i += size
			}
		}
	}
	if styled {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

// isPlain reports whether s has nothing to remove or expand.
func isPlain(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			return false
		}
		if c == 0xc2 && i+1 < len(s) && s[i+1] >= 0x80 && s[i+1] <= 0x9f {
			return false // UTF-8 encoding of a C1 control
		}
	}
	return true
}

// escape measures the escape sequence at the start of s (s[0] == ESC) and
// reports whether it is SGR.
func escape(s string) (n int, sgr bool) {
	if len(s) < 2 {
		return len(s), false
	}
	switch s[1] {
	case '[':
		n = 2 + csiLen(s[2:])
		return n, isSGR(s[2:n])
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM, APC: strings up to ST/BEL
		return 2 + stringLen(s[2:]), false
	default:
		// Two-byte (and nF multi-byte) escapes: ESC, any intermediate
		// bytes 0x20–0x2f, then one final byte.
		i := 1
		for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
			i++
		}
		if i < len(s) {
			i++
		}
		return i, false
	}
}

// csiLen measures a CSI body: parameter bytes 0x30–0x3f, intermediates
// 0x20–0x2f, then a final byte 0x40–0x7e. An unterminated sequence runs to
// the end of the line, so none of it is printed.
func csiLen(s string) int {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 0x40 && c <= 0x7e:
			return i + 1
		case c >= 0x20 && c <= 0x3f:
		default:
			return i // malformed: drop what we have, keep the rest as text
		}
	}
	return len(s)
}

// isSGR reports whether a measured CSI body ("1;31m") is Select Graphic
// Rendition with plain numeric parameters.
func isSGR(body string) bool {
	if body == "" || body[len(body)-1] != 'm' {
		return false
	}
	for _, c := range []byte(body[:len(body)-1]) {
		if (c < '0' || c > '9') && c != ';' && c != ':' {
			return false
		}
	}
	return true
}

// stringLen measures a control string body up to and including its
// terminator: BEL, ESC \, or the C1 ST (U+009C).
func stringLen(s string) int {
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == bel:
			return i + 1
		case s[i] == esc && i+1 < len(s) && s[i+1] == '\\':
			return i + 2
		case s[i] == 0xc2 && i+1 < len(s) && s[i+1] == 0x9c:
			return i + 2
		}
	}
	return len(s)
}
