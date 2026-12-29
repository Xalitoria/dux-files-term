// Package termtheme reads the colours of the user's own terminal from its config files.
package termtheme

import (
	"image/color"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxIncludeDepth = 4

// Profile is the look and behaviour of a terminal. Anything its config leaves out stays unset.
type Profile struct {
	Fg, Bg, Cursor           color.Color
	SelectionFg, SelectionBg color.Color
	ANSI                     [16]color.Color
	Opacity                  float64

	// Word characters say what a word is, delimiters say what ends one. Terminals use one or the other.
	WordChars, WordDelims string
	CopyOnSelect          bool
	Keys                  map[string][]string
	FontFamily            string
	FontSize              float64

	// Shape is "block", "bar" or "underline". Programs can still change it with escape sequences.
	CursorShape string
	CursorBlink bool

	// What right and middle clicks do, as the Click constants. Unset leaves the choice to the view.
	RightClick, MiddleClick string

	// Lines kept above the screen; UnlimitedScrollback asks for all the dock allows. 0 leaves the dock's own size.
	ScrollbackLines int
	// Lines scrolled per wheel notch. 0 leaves the dock's own speed.
	WheelLines float64
	// What a bell does, as the Bell constants. Nil leaves the choice to the view; empty keeps it quiet.
	Bell []string
}

func newProfile() Profile {
	return Profile{Opacity: 1}
}

// A config that sets nothing this package follows has nothing to follow.
func (c Profile) usable() bool {
	switch {
	case c.Fg != nil, c.Bg != nil, c.Cursor != nil, c.SelectionFg != nil, c.SelectionBg != nil, c.Opacity < 1:
		return true
	case c.WordChars != "", c.WordDelims != "", c.CopyOnSelect, len(c.Keys) > 0, c.FontFamily != "", c.FontSize > 0, c.CursorShape != "", c.CursorBlink:
		return true
	case c.ScrollbackLines != 0, c.WheelLines > 0, c.Bell != nil, c.RightClick != "", c.MiddleClick != "":
		return true
	}
	for _, ansi := range c.ANSI {
		if ansi != nil {
			return true
		}
	}
	return false
}

type sources struct {
	home       string
	configHome string
	dataHome   string
	configDirs []string
	dataDirs   []string
	desktop    string
	terminal   string
	preferred  string
	dconf      func(path string) string
}

type reader func(s sources) (Profile, bool)

type terminal struct {
	ids  []string
	read reader
	// ctrlZoom is set for terminals that zoom with Ctrl+Plus, Ctrl+Minus and Ctrl+0 out of the box.
	ctrlZoom bool
	// The clicks the terminal has out of the box, for configs that do not say.
	right, middle string
	// The keys that open the terminal's scrollback search out of the box. Kitty has no search; its scrollback pager key stands in.
	search []string
	// The scrollback size, wheel speed and bell the terminal has out of the box.
	scrollback int
	wheel      float64
	bell       []string
}

// Names that say nothing about which terminal runs, so they don't count as a default.
var genericTerminals = []string{"x-terminal-emulator", "xdg-terminal-exec", "terminal"}

var (
	searchF  = []string{"ctrl+shift+f"}
	searchFB = []string{"ctrl+shift+f", "ctrl+shift+b"}
)

var terminals = []terminal{
	{ids: []string{"kitty"}, read: readKitty, right: ClickExtend, middle: ClickPrimaryPaste, search: []string{"ctrl+shift+h"}, scrollback: 2000, wheel: 5, bell: bellOf(true, false, true)},
	{ids: []string{"ghostty", "com.mitchellh.ghostty"}, read: readGhostty, ctrlZoom: true, right: ClickMenu, middle: ClickPrimaryPaste, search: searchF, scrollback: UnlimitedScrollback, wheel: 3, bell: bellOf(false, false, true)},
	{ids: []string{"alacritty"}, read: readAlacritty, ctrlZoom: true, right: ClickExtend, middle: ClickPrimaryPaste, search: searchFB, scrollback: 10000, wheel: 3, bell: quietBell},
	{ids: []string{"foot", "footclient", "org.codeberg.dnkl.foot", "org.codeberg.dnkl.footclient"}, read: readFoot, ctrlZoom: true, right: ClickExtend, middle: ClickPrimaryPaste, search: []string{"ctrl+shift+r"}, scrollback: 1000, wheel: 3, bell: quietBell},
	{ids: []string{"wezterm", "org.wezfurlong.wezterm"}, read: readWezterm, ctrlZoom: true, right: ClickNone, middle: ClickPrimaryPaste, search: searchF, scrollback: 3500, wheel: 3, bell: bellOf(true, false, false)},
	{ids: []string{"konsole", "org.kde.konsole"}, read: readKonsole, ctrlZoom: true, right: ClickMenu, middle: ClickPrimaryPaste, search: searchF, scrollback: 1000, wheel: 3, bell: bellOf(true, false, false)},
	{ids: []string{"rio", "com.raphamorim.rio"}, read: readRio, ctrlZoom: true, search: searchFB, wheel: 3},
	{ids: []string{"xfce4-terminal"}, read: readXfce, ctrlZoom: true, right: ClickMenu, middle: ClickPrimaryPaste, search: searchF, scrollback: 1000, wheel: 3, bell: quietBell},
	{ids: []string{"gnome-terminal", "org.gnome.terminal"}, read: readGnomeTerminal, ctrlZoom: true, right: ClickMenu, middle: ClickPrimaryPaste, search: searchF, scrollback: 10000, wheel: 3, bell: bellOf(true, false, false)},
	{ids: []string{"terminator"}, read: readTerminator, ctrlZoom: true, right: ClickMenu, middle: ClickPrimaryPaste, search: searchF, scrollback: 500, wheel: 3, bell: bellOf(false, false, true)},
	{ids: []string{"urxvt", "urxvtc", "rxvt-unicode"}, read: readXresources("urxvt", "rxvt"), right: ClickExtend, middle: ClickPrimaryPaste, scrollback: 1000, wheel: 5, bell: bellOf(true, false, false)},
	{ids: []string{"xterm", "uxterm"}, read: readXresources("xterm", "uxterm"), right: ClickExtend, middle: ClickPrimaryPaste, scrollback: 1024, wheel: 5, bell: bellOf(true, false, false)},
}

// Load follows the colours of the preferred terminal, else the default one, else the first supported one that has a config.
func Load(preferred string) (Profile, bool) {
	s := hostSources()
	s.preferred = normalizeTerminal(preferred)
	return load(s)
}

func load(s sources) (Profile, bool) {
	if name := s.defaultTerminal(); name != "" && !slices.Contains(genericTerminals, name) {
		for _, t := range terminals {
			if slices.Contains(t.ids, name) {
				return t.loadOrDefaults(s), true
			}
		}
		return Profile{}, false
	}
	for _, t := range terminals {
		if profile, ok := t.load(s); ok {
			return profile, true
		}
	}
	return Profile{}, false
}

// A terminal the user picked keeps its own defaults when it has no config file yet.
func (t terminal) loadOrDefaults(s sources) Profile {
	profile, ok := t.read(s)
	if !ok {
		profile = newProfile()
	}
	return t.withDefaults(profile)
}

func (t terminal) load(s sources) (Profile, bool) {
	profile, ok := t.read(s)
	if !ok {
		return profile, false
	}
	return t.withDefaults(profile), true
}

func (t terminal) withDefaults(profile Profile) Profile {
	profile = profile.sanitize()
	if t.ctrlZoom {
		profile.addKeys(ctrlZoomKeys)
	}
	profile.addKeys(map[string][]string{ActionSearch: t.search})
	profile.setClickDefaults(t.right, t.middle)
	profile.setSettingDefaults(t.scrollback, t.wheel, t.bell)
	return profile
}

func (c Profile) sanitize() Profile {
	c.Opacity = clampOpacity(c.Opacity)
	if !finite(c.FontSize) || c.FontSize < 0 {
		c.FontSize = 0
	}
	if !finite(c.WheelLines) || c.WheelLines < 0 {
		c.WheelLines = 0
	}
	return c
}

func finite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func hostSources() sources {
	home, _ := os.UserHomeDir()
	configHome := envOr("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dataHome := envOr("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	configDirs := filepath.SplitList(envOr("XDG_CONFIG_DIRS", "/etc/xdg"))
	dataDirs := filepath.SplitList(envOr("XDG_DATA_DIRS", "/usr/local/share:/usr/share"))
	// A Flatpak moves the XDG folders into ~/.var, where the host's terminal configs are not.
	configDirs = append([]string{filepath.Join(home, ".config")}, configDirs...)
	dataDirs = append([]string{filepath.Join(home, ".local", "share")}, dataDirs...)
	return sources{
		home:       home,
		configHome: configHome,
		dataHome:   dataHome,
		configDirs: configDirs,
		dataDirs:   dataDirs,
		desktop:    strings.ToLower(strings.Split(os.Getenv("XDG_CURRENT_DESKTOP"), ":")[0]),
		terminal:   os.Getenv("TERMINAL"),
		dconf:      dconfDump,
	}
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func (s sources) configFiles(rel ...string) []string {
	var paths []string
	for _, dir := range append([]string{s.configHome}, s.configDirs...) {
		for _, name := range rel {
			paths = append(paths, filepath.Join(dir, name))
		}
	}
	return paths
}

func (s sources) dataFiles(rel string) []string {
	paths := []string{filepath.Join(s.dataHome, rel)}
	for _, dir := range s.dataDirs {
		paths = append(paths, filepath.Join(dir, rel))
	}
	return paths
}

// The preferred terminal wins, then the xdg-terminal-exec lists, then $TERMINAL.
func (s sources) defaultTerminal() string {
	if s.preferred != "" {
		return s.preferred
	}
	lists := []string{"xdg-terminals.list"}
	if s.desktop != "" {
		lists = []string{s.desktop + "-xdg-terminals.list", "xdg-terminals.list"}
	}
	for _, path := range s.configFiles(lists...) {
		if name := firstTerminalEntry(path); name != "" {
			return name
		}
	}
	return normalizeTerminal(s.terminal)
}

func firstTerminalEntry(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		line, _, _ = strings.Cut(line, ":")
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "-") {
			continue
		}
		return normalizeTerminal(strings.TrimPrefix(line, "+"))
	}
	return ""
}

func normalizeTerminal(name string) string {
	fields := strings.Fields(name)
	if len(fields) == 0 {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(filepath.Base(fields[0])), ".desktop")
}

func readFirst(paths []string) ([]byte, string, bool) {
	for _, path := range paths {
		if data, err := os.ReadFile(path); err == nil {
			return data, path, true
		}
	}
	return nil, "", false
}

func resolveFrom(path, included string) string {
	if filepath.IsAbs(included) {
		return included
	}
	return filepath.Join(filepath.Dir(path), included)
}

func clampOpacity(value float64) float64 {
	if !finite(value) {
		return 1
	}
	return min(max(value, 0), 1)
}
