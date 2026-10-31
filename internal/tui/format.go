package tui

import (
	"fmt"
	"image/color"
	"math"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	pulsev1 "github.com/Secret-Forest-Production/serverpulse/gen/serverpulse/v1"
)

// ANSI palette colors adapt to the user's terminal theme, so the dashboard
// reads well on both dark and light backgrounds without detection.
var (
	colGreen  = lipgloss.Color("2")
	colYellow = lipgloss.Color("3")
	colRed    = lipgloss.Color("1")
	colBlue   = lipgloss.Color("4")
	colCyan   = lipgloss.Color("6")
	colGray   = lipgloss.Color("8")

	styleBold  = lipgloss.NewStyle().Bold(true)
	styleFaint = lipgloss.NewStyle().Faint(true)
	styleTitle = lipgloss.NewStyle().Bold(true).Foreground(colCyan)
	styleSel   = lipgloss.NewStyle().Reverse(true)
)

func fg(c color.Color) lipgloss.Style { return lipgloss.NewStyle().Foreground(c) }

// percentColor follows CLI-02: green < 70%, yellow 70–89%, red ≥ 90%.
func percentColor(p float64) color.Color {
	switch {
	case p >= 90:
		return colRed
	case p >= 70:
		return colYellow
	default:
		return colGreen
	}
}

// tempColor: green < 60°C, yellow 60–74°C, red ≥ 75°C.
func tempColor(t float64) color.Color {
	switch {
	case t >= 75:
		return colRed
	case t >= 60:
		return colYellow
	default:
		return colGreen
	}
}

func gauge(width int, pct float64) string {
	width = max(width, 1)
	filled := int(math.Round(min(max(pct, 0), 100) / 100 * float64(width)))
	return fg(percentColor(pct)).Render(strings.Repeat("█", filled)) +
		styleFaint.Render(strings.Repeat("░", width-filled))
}

func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	v := float64(b) / float64(div)
	suffix := "KMGTPE"[exp : exp+1]
	if v < 10 {
		return fmt.Sprintf("%.1f%s", v, suffix)
	}
	return fmt.Sprintf("%.0f%s", v, suffix)
}

func humanRate(b uint64) string { return humanBytes(b) + "/s" }

func humanDuration(d time.Duration) string {
	d = d.Round(time.Second)
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%dm", mins)
	default:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
}

// fit truncates (with an ellipsis) or right-pads s to exactly w cells.
// ANSI styling inside s is preserved.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = ansi.Truncate(s, w, "…")
	if pad := w - lipgloss.Width(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}

func statusGlyph(s pulsev1.NodeStatus) string {
	switch s {
	case pulsev1.NodeStatus_NODE_STATUS_ONLINE:
		return fg(colGreen).Render("●")
	case pulsev1.NodeStatus_NODE_STATUS_STALE:
		return fg(colYellow).Render("◐")
	default:
		return fg(colRed).Render("○")
	}
}

func stateLabel(s pulsev1.ContainerState) (string, color.Color) {
	switch s {
	case pulsev1.ContainerState_CONTAINER_STATE_RUNNING:
		return "running", colGreen
	case pulsev1.ContainerState_CONTAINER_STATE_EXITED:
		return "exited", colGray
	case pulsev1.ContainerState_CONTAINER_STATE_RESTARTING:
		return "restarting", colYellow
	case pulsev1.ContainerState_CONTAINER_STATE_PAUSED:
		return "paused", colYellow
	case pulsev1.ContainerState_CONTAINER_STATE_CREATED:
		return "created", colBlue
	case pulsev1.ContainerState_CONTAINER_STATE_REMOVING:
		return "removing", colYellow
	case pulsev1.ContainerState_CONTAINER_STATE_DEAD:
		return "dead", colRed
	default:
		return "unknown", colGray
	}
}

func healthStyle(h string) lipgloss.Style {
	switch h {
	case "healthy":
		return fg(colGreen)
	case "unhealthy":
		return fg(colRed).Bold(true)
	case "starting":
		return fg(colYellow)
	default:
		return styleFaint
	}
}

func secs(s uint64) time.Duration { return time.Duration(s) * time.Second }

// fitLeft shortens s from the left ("…/DAIYAN 02"), keeping the end of a
// path, which is usually the part that tells mounts apart.
func fitLeft(s string, w int) string {
	r := []rune(s)
	if len(r) <= w || w < 2 {
		return s
	}
	return "…" + string(r[len(r)-(w-1):])
}
