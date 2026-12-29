package termtheme

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	resourceKey      = regexp.MustCompile(`^(color(\d+)|foreground|background|cursorcolor|savelines|translations)$`)
	includeLine      = regexp.MustCompile(`^#\s*include\s+"([^"]+)"`)
	xtermWheelAction = regexp.MustCompile(`^(?:none\s*)?<?btn[45]down>?\s*:\s*scroll-(?:back|forw)\(\s*(\d+)\s*(?:,\s*lines?\b[^)]*)?\)$`)
)

// Specific resources (URxvt.color1) beat loose ones (*color1), whatever their order.
type resources struct {
	loose, specific map[string]string
}

// xterm and urxvt take their colours from the X resources, so the apps argument is their class names.
func readXresources(apps ...string) reader {
	return func(s sources) (Profile, bool) {
		files := []string{filepath.Join(s.home, ".Xresources"), filepath.Join(s.home, ".Xdefaults")}
		found := resources{loose: map[string]string{}, specific: map[string]string{}}
		read := false
		for _, path := range files {
			if readResources(path, 0, apps, found) {
				read = true
				break
			}
		}
		if !read {
			return Profile{}, false
		}
		lookup := func(key string) string {
			if value := found.specific[key]; value != "" {
				return value
			}
			return found.loose[key]
		}

		colors := newProfile()
		colors.Fg = tint(lookup("foreground"))
		colors.Bg = tint(lookup("background"))
		colors.Cursor = tint(lookup("cursorcolor"))
		for i := range colors.ANSI {
			colors.ANSI[i] = tint(lookup("color" + strconv.Itoa(i)))
		}
		colors.ScrollbackLines = parseLines(lookup("savelines"))
		if slices.Contains(apps, "xterm") {
			colors.WheelLines = xtermWheel(lookup("translations"))
		}
		return colors, colors.usable()
	}
}

func readResources(path string, depth int, apps []string, into resources) bool {
	data, err := os.ReadFile(path)
	if err != nil || depth > maxIncludeDepth {
		return false
	}
	for _, line := range logicalLines(string(data)) {
		line = strings.TrimSpace(line)
		if match := includeLine.FindStringSubmatch(line); match != nil {
			readResources(resolveFrom(path, match[1]), depth+1, apps, into)
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if !found || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(name)), func(r rune) bool { return r == '.' || r == '*' })
		if len(parts) == 0 || !resourceKey.MatchString(parts[len(parts)-1]) {
			continue
		}
		key := parts[len(parts)-1]
		if key == "translations" && len(parts) >= 2 && parts[len(parts)-2] == "scrollbar" {
			continue
		}
		app := ""
		if !strings.HasPrefix(name, "*") && !strings.HasPrefix(name, ".") && len(parts) > 1 {
			app = parts[0]
		}
		switch {
		case app == "":
			into.loose[key] = strings.TrimSpace(value)
		case containsFold(apps, app):
			into.specific[key] = strings.TrimSpace(value)
		}
	}
	return true
}

func logicalLines(text string) []string {
	raw := strings.Split(text, "\n")
	lines := make([]string, 0, len(raw))
	var current strings.Builder
	for _, line := range raw {
		line = strings.TrimSuffix(line, "\r")
		if trimmed, cont := strings.CutSuffix(line, `\`); cont {
			current.WriteString(trimmed)
			continue
		}
		if current.Len() > 0 {
			current.WriteString(line)
			lines = append(lines, current.String())
			current.Reset()
			continue
		}
		lines = append(lines, line)
	}
	if current.Len() > 0 {
		lines = append(lines, current.String())
	}
	return lines
}

func xtermWheel(translations string) float64 {
	var lines float64
	for _, entry := range strings.Split(strings.ToLower(translations), `\n`) {
		entry = strings.TrimSpace(entry)
		for _, directive := range []string{"#override", "#augment", "#replace"} {
			entry = strings.TrimSpace(strings.TrimPrefix(entry, directive))
		}
		if match := xtermWheelAction.FindStringSubmatch(entry); match != nil {
			if n := parsePositive(match[1]); n > 0 {
				lines = n
			}
		}
	}
	return lines
}

func containsFold(list []string, item string) bool {
	for _, entry := range list {
		if strings.EqualFold(entry, item) {
			return true
		}
	}
	return false
}
