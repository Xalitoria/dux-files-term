package terminal

import (
	"math"
	"slices"

	"github.com/duxlabs-dev/dux-files/core/internal/termtheme"
)

func finiteOr(value, fallback float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return fallback
	}
	return value
}

func colorsPayload(colors termtheme.Profile) map[string]any {
	opacity := min(max(finiteOr(colors.Opacity, 1), 0), 1)
	return map[string]any{
		"fg":      hexColor(colors.Fg, nil),
		"bg":      hexColor(colors.Bg, nil),
		"cursor":  hexColor(colors.Cursor, nil),
		"opacity": opacity,

		"selectionFg": hexColor(colors.SelectionFg, nil),
		"selectionBg": hexColor(colors.SelectionBg, nil),
	}
}

func behaviorPayload(profile termtheme.Profile) map[string]any {
	keys := profile.Keys
	if keys == nil {
		keys = map[string][]string{}
	}
	return map[string]any{
		"wordChars":    profile.WordChars,
		"wordDelims":   profile.WordDelims,
		"copyOnSelect": profile.CopyOnSelect,
		"keys":         keys,
		"fontFamily":   profile.FontFamily,
		"fontSize":     max(finiteOr(profile.FontSize, 0), 0),
		"cursorShape":  profile.CursorShape,
		"cursorBlink":  profile.CursorBlink,
		"rightClick":   profile.RightClick,
		"middleClick":  profile.MiddleClick,
		"wheelLines":   max(finiteOr(profile.WheelLines, 0), 0),
		"bell":         profile.Bell,
	}
}

func (s *Session) applyProfile(profile termtheme.Profile) {
	s.applyColors(profile)
	s.scrollback = scrollbackSize(profile.ScrollbackLines)
	s.emu.SetScrollbackSize(scrollbackCap(s.scrollback, s.emu.Width()))
	s.emuDirty = true
	s.bellAudio = slices.Contains(profile.Bell, termtheme.BellAudio)
}

func scrollbackCap(lines, cols int) int {
	return min(lines, maxScrollbackCells/max(cols, 1))
}

// The dock keeps at most maxScrollbackLines, however many the terminal would.
func scrollbackSize(lines int) int {
	switch {
	case lines == 0:
		return scrollbackLines
	case lines < 0:
		return maxScrollbackLines
	}
	return min(lines, maxScrollbackLines)
}

func (s *Session) applyColors(colors termtheme.Profile) {
	for i, c := range colors.ANSI {
		s.emu.SetIndexedColor(i, c)
	}
	s.emu.SetDefaultForegroundColor(colors.Fg)
	s.emu.SetDefaultBackgroundColor(colors.Bg)
	s.emu.SetDefaultCursorColor(colors.Cursor)
}
