package terminal

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/creack/pty"
	"github.com/duxlabs-dev/dux-files/core/internal/termtheme"
	"github.com/duxlabs-dev/dux-files/core/internal/wire"
	"github.com/duxlabs-dev/dux-go/files"
	"github.com/duxlabs-dev/dux-go/ipc"
	"github.com/duxlabs-dev/dux-go/ipc/params"
)

type Manager struct {
	publish    Publisher
	sandboxed  bool
	hostSpawn  bool
	mountRoots []string

	mu       sync.Mutex
	sessions map[string]*Session
	lastID   int
}

func NewManager(publish Publisher, sandboxed, hostSpawn bool) *Manager {
	return &Manager{publish: publish, sandboxed: sandboxed, hostSpawn: hostSpawn, sessions: map[string]*Session{}}
}

// SetMountRoots restricts automatic SSH following to directories directly under the listed mount roots.
func (m *Manager) SetMountRoots(roots []string) {
	m.mountRoots = append([]string(nil), roots...)
}

// Attach replays a full snapshot for each subscribed terminal topic, or emits exited if it already ended.
func (m *Manager) Attach(topics []string) {
	for _, topic := range topics {
		id, ok := strings.CutPrefix(topic, "terminal:")
		if !ok || id == "" {
			continue
		}
		if session := m.session(id); session != nil && session.RequestSnapshot() {
			continue
		}
		go m.publish(topic, map[string]any{"exited": true})
	}
}

func Handles(method string) bool {
	return strings.HasPrefix(method, "terminal.")
}

func (m *Manager) Handle(ctx context.Context, w *ipc.ConnWriter, req ipc.Request) {
	if req.Method == "terminal.open" {
		m.handleOpen(ctx, w, req)
		return
	}
	session := m.session(params.StringOpt(req.Params, "id", ""))
	if session == nil {
		wire.RespondError(w, req.ID, wire.Invalid("no such terminal"))
		return
	}
	switch req.Method {
	case "terminal.input":
		if err := session.Input(params.IntOpt(req.Params, "seq", 0), input{
			key:    params.StringOpt(req.Params, "key", ""),
			text:   params.StringOpt(req.Params, "text", ""),
			mods:   params.IntOpt(req.Params, "mods", 0),
			paste:  params.BoolOpt(req.Params, "paste", false),
			mouse:  params.StringOpt(req.Params, "mouse", ""),
			x:      params.IntOpt(req.Params, "x", 0),
			y:      params.IntOpt(req.Params, "y", 0),
			button: params.StringOpt(req.Params, "button", "none"),
		}); err != nil {
			wire.RespondError(w, req.ID, wire.Fail(files.CodeBusy, "%v", err))
			return
		}
		w.Respond(req.ID, map[string]any{})
	case "terminal.resize":
		session.Resize(params.IntOpt(req.Params, "cols", 80), params.IntOpt(req.Params, "rows", 24), params.IntOpt(req.Params, "cellWidth", 0), params.IntOpt(req.Params, "cellHeight", 0))
		w.Respond(req.ID, map[string]any{})
	case "terminal.focus":
		session.Focus(params.BoolOpt(req.Params, "focused", false))
		w.Respond(req.ID, map[string]any{})
	case "terminal.restyle":
		session.Restyle(themeOf(params.StringOpt(req.Params, "terminal", "")))
		w.Respond(req.ID, map[string]any{})
	case "terminal.scroll":
		session.Scroll(params.IntOpt(req.Params, "lines", 0))
		w.Respond(req.ID, map[string]any{})
	case "terminal.search":
		count, index := session.Search(params.StringOpt(req.Params, "query", ""), params.IntOpt(req.Params, "step", 0))
		w.Respond(req.ID, map[string]any{"count": count, "index": index})
	case "terminal.cd":
		w.Respond(req.ID, map[string]any{"sent": session.FollowDirectory(params.StringOpt(req.Params, "path", ""))})
	case "terminal.close":
		session.Close()
		w.Respond(req.ID, map[string]any{})
	default:
		w.RespondError(req.ID, "unknown terminal method: "+req.Method)
	}
}

// The session lives as long as the connection that opened it, so a crashed UI leaves no shells behind.
func (m *Manager) handleOpen(ctx context.Context, w *ipc.ConnWriter, req ipc.Request) {
	if m.sandboxed && !m.hostSpawn {
		wire.RespondError(w, req.ID, &files.Error{Code: files.CodeSandboxed, Err: errors.New("the terminal needs to run commands on the host")})
		return
	}
	cwd := params.StringOpt(req.Params, "cwd", "")
	home, _ := os.UserHomeDir()
	roots := m.mountRoots
	if roots == nil {
		roots = defaultMountRoots()
	}
	remoteCwd := ""
	switch {
	case !isDir(cwd):
		cwd = home
	case !m.sandboxed:
		if _, isRemote := parseRemoteIn(cwd, roots); isRemote {
			remoteCwd = cwd
			if home != "" {
				cwd = home
			}
		}
	}

	m.mu.Lock()
	m.lastID++
	id := strconv.Itoa(m.lastID)
	m.mu.Unlock()

	var profile *termtheme.Profile
	if loaded, ok := termtheme.Load(params.StringOpt(req.Params, "terminal", "")); ok {
		profile = &loaded
	}

	cols := params.IntOpt(req.Params, "cols", 80)
	rows := params.IntOpt(req.Params, "rows", 24)
	cellW := min(max(params.IntOpt(req.Params, "cellWidth", 0), 0), maxCellPixels)
	cellH := min(max(params.IntOpt(req.Params, "cellHeight", 0), 0), maxCellPixels)
	topic := "terminal:" + id
	session, err := startSession(topic, shellArgv(m.sandboxed, cwd, os.Getenv("SHELL")), cwd,
		cols, rows, !m.sandboxed, profile, m.publish)
	if err != nil {
		wire.RespondError(w, req.ID, err)
		return
	}

	session.mu.Lock()
	session.mountRoots = m.mountRoots
	if cellW > 0 && cellH > 0 {
		c, r := clampSize(cols, rows)
		session.cellW, session.cellH = cellW, cellH
		session.sized = pty.Winsize{Cols: uint16(c), Rows: uint16(r), X: uint16(c * cellW), Y: uint16(r * cellH)}
		_ = pty.Setsize(session.pty, &session.sized)
	}
	session.mu.Unlock()
	m.mu.Lock()
	m.sessions[id] = session
	m.mu.Unlock()

	if remoteCwd != "" {
		go session.followOnStart(remoteCwd)
	}

	go session.wait(func() { m.forget(id) })
	go func() {
		select {
		case <-ctx.Done():
			session.Close()
		case <-session.done:
		}
	}()
	opened := map[string]any{"id": id, "topic": topic, "follow": session.follow}
	if profile != nil {
		opened["colors"] = colorsPayload(*profile)
		opened["behavior"] = behaviorPayload(*profile)
	}
	w.Respond(req.ID, opened)
}

func themeOf(terminal string) termtheme.Profile {
	if loaded, ok := termtheme.Load(terminal); ok {
		return loaded
	}
	return termtheme.Profile{Opacity: 1}
}

// A sandboxed shell runs on the host, where the foreground process group cannot be read, so it never follows folders.
func shellArgv(sandboxed bool, cwd, shell string) []string {
	if sandboxed {
		return []string{"flatpak-spawn", "--host", "--watch-bus", "--directory=" + cwd,
			"--env=TERM=xterm-256color", "--env=COLORTERM=truecolor",
			"sh", "-c", `exec "${SHELL:-/bin/sh}"`}
	}
	if shell == "" {
		shell = "/bin/sh"
	}
	return []string{shell}
}

func (m *Manager) session(id string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (m *Manager) forget(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, id)
}

func (m *Manager) Close() {
	m.mu.Lock()
	sessions := make([]*Session, 0, len(m.sessions))
	for _, session := range m.sessions {
		sessions = append(sessions, session)
	}
	m.mu.Unlock()
	for _, session := range sessions {
		session.Close()
	}
}
