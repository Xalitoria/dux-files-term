package terminal

import (
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	remoteHost = regexp.MustCompile(`^[A-Za-z0-9:][A-Za-z0-9._:%-]*$`)
	remoteUser = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@-]*$`)
)

// An sftp location gvfs exposes under a recognized mount root.
type remote struct {
	host, user string
	port       int
	dir        string
}

func (r remote) key() string {
	return r.user + "@" + r.host + ":" + strconv.Itoa(r.port)
}

func defaultMountRoots() []string {
	var roots []string
	if runtime := os.Getenv("XDG_RUNTIME_DIR"); runtime != "" {
		roots = append(roots, filepath.Join(runtime, "gvfs"))
	}
	roots = append(roots, filepath.Join("/run/user", strconv.Itoa(os.Getuid()), "gvfs"))
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots, filepath.Join(home, ".gvfs"))
	}
	return roots
}

func parseRemoteIn(dir string, roots []string) (remote, bool) {
	clean := path.Clean(dir)
	if !strings.HasPrefix(clean, "/") {
		return remote{}, false
	}
	for _, root := range roots {
		base := path.Clean(root)
		if base == "" || base == "/" || base == "." {
			continue
		}
		rest, ok := strings.CutPrefix(clean, base+"/")
		if !ok || rest == "" {
			continue
		}
		segment, sub, _ := strings.Cut(rest, "/")
		kind, fields, found := strings.Cut(segment, ":")
		if !found || (kind != "sftp" && kind != "ssh") {
			continue
		}
		return remoteFrom(fields, path.Clean("/"+sub))
	}
	return remote{}, false
}

func remoteFrom(fields, dir string) (remote, bool) {
	r := remote{dir: dir}
	for _, field := range strings.Split(fields, ",") {
		name, value, _ := strings.Cut(field, "=")
		value, err := url.PathUnescape(value)
		if err != nil {
			return remote{}, false
		}
		switch name {
		case "host":
			r.host = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
		case "user":
			r.user = value
		case "port":
			if r.port, _ = strconv.Atoi(value); r.port == 22 {
				r.port = 0
			}
		}
	}
	valid := remoteHost.MatchString(r.host) && (r.user == "" || remoteUser.MatchString(r.user)) && r.port >= 0 && r.port < 65536
	return r, valid
}

// Starts a login shell in the folder on the other side, and ends back in the local shell when it exits.
func sshCommand(r remote) string {
	args := []string{"ssh", "-t"}
	if r.port > 0 {
		args = append(args, "-p", strconv.Itoa(r.port))
	}
	target := r.host
	if r.user != "" {
		target = r.user + "@" + r.host
	}
	script := r.shellScript()
	return "\x05\x15 " + strings.Join(append(args, "--", target, shellQuote(script)), " ") + "\r"
}

const leaveCommand = "\x05\x15 exit\r"

func (r remote) shellScript() string {
	return "cd " + shellQuote(r.dir) + `; exec "${SHELL:-/bin/sh}" -l`
}

func remoteCdCommand(dir string) string {
	return "\x05\x15 cd -- " + shellQuote(dir) + "\r"
}

func commandName(pid int) string {
	name, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	return strings.TrimSpace(string(name))
}
