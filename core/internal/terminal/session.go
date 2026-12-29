package terminal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
	"github.com/duxlabs-dev/dux-files/core/internal/termtheme"
	"github.com/duxlabs-dev/dux-go/log"
	"golang.org/x/sys/unix"
)

const (
	frameInterval          = 8 * time.Millisecond
	scrollbackLines        = 1000
	maxScrollbackLines     = 5000
	maxScrollbackCells     = 500_000
	maxCols                = 500
	maxCellPixels          = 64
	maxRows                = 200
	maxQueuedInputs        = 64
	inputGapTimeout        = 250 * time.Millisecond
	pasteEnvelopeBytes     = 16
	inputPumpChunkBytes    = 4096
	startBracketedAttempts = 20

	maxClipboardBytes = 1 << 20
	syncTimeout       = 150 * time.Millisecond
	leavePoll         = 50 * time.Millisecond
	leaveAttempts     = 60
	closeKillTimeout  = 2 * time.Second
)

type Publisher func(topic string, data any)

type frameLine struct {
	Y    int             `json:"y"`
	Runs json.RawMessage `json:"runs"`
}

type cursor struct {
	X       int  `json:"x"`
	Y       int  `json:"y"`
	Visible bool `json:"visible"`

	// Set once a program picks a cursor of its own; until then the terminal's own setting applies.
	Shape string `json:"shape,omitempty"`
	Blink bool   `json:"blink,omitempty"`
}

type frame struct {
	Seq        uint64      `json:"seq,omitempty"`
	Shift      int         `json:"shift,omitempty"`
	Cols       int         `json:"cols"`
	Rows       int         `json:"rows"`
	Lines      []frameLine `json:"lines"`
	Cursor     cursor      `json:"cursor"`
	Scroll     int         `json:"scroll"`
	Scrollback int         `json:"scrollback"`
	Title      string      `json:"title"`
	Mouse      int         `json:"mouse"`
	Clipboard  *string     `json:"clipboard,omitempty"`
	Matches    []match     `json:"matches,omitempty"`
	Bell       bool        `json:"bell,omitempty"`

	Images     []frameImage    `json:"images,omitempty"`
	Dropped    []int           `json:"dropped,omitempty"`
	Placements json.RawMessage `json:"placements,omitempty"`
}

type pendingLine struct {
	y    int
	runs []run
}

type frameSnapshot struct {
	frame frame
	dirty []pendingLine
}

func encodeFrame(snap frameSnapshot) frame {
	out := snap.frame
	out.Lines = make([]frameLine, len(snap.dirty))
	for i, line := range snap.dirty {
		out.Lines[i] = frameLine{Y: line.y, Runs: encodeRow(line.runs)}
	}
	return out
}

type input struct {
	key    string
	text   string
	mods   int
	paste  bool
	mouse  string
	x, y   int
	button string
}

type Session struct {
	topic    string
	publish  Publisher
	cmd      *exec.Cmd
	pty      *os.File
	follow   bool
	done     chan struct{}
	exited   chan struct{}
	exitOnce sync.Once
	pumped   chan struct{}
	writes   *writeQueue

	// Lock order: pubMu before mu. pubMu serializes frame publication and keeps encoding off mu.
	pubMu sync.Mutex

	mu             sync.Mutex
	emu            *vt.Emulator
	gfx            *graphics
	rows           [][]run
	rowHashes      []uint64
	frameSeq       uint64
	lastFlush      time.Time
	flushTimer     *time.Timer
	lastCursor     cursor
	lastTitle      string
	lastScroll     int
	lastScrollback int
	lastTop        int
	lastAlt        bool
	emuDirty       bool
	mouse          mouseTracker
	cellW          int
	cellH          int
	sized          pty.Winsize
	lastMouse      int
	styled         bool
	bracketed      bool
	cursorKeys     bool
	mountRoots     []string
	remoteKey      string
	remoteDir      string
	pending        string
	leaving        bool
	clipboard      *string
	syncSince      time.Time
	title          string
	scroll         int
	scrollback     int
	scheduled      bool
	closed         bool
	focused        bool
	restyle        *termtheme.Profile
	search         searchState
	searchDirty    bool
	lastFound      []match
	rang           bool
	bellAudio      bool
	lastBell       time.Time
	userInput      bool

	// Lock order: inputMu before mu.
	inputMu  sync.Mutex
	nextSeq  int
	queued   map[int]input
	gapTimer *time.Timer
}

func startSession(topic string, argv []string, cwd string, cols, rows int, follow bool, colors *termtheme.Profile, publish Publisher) (*Session, error) {
	if len(argv) == 0 {
		return nil, errors.New("no shell to run")
	}
	cols, rows = clampSize(cols, rows)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "COLORTERM=truecolor")
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)})
	if err != nil {
		return nil, err
	}

	emu := vt.NewEmulator(cols, rows)
	emu.SetScrollbackSize(scrollbackCap(scrollbackLines, cols))
	s := &Session{
		topic:          topic,
		publish:        publish,
		cmd:            cmd,
		pty:            ptmx,
		follow:         follow,
		done:           make(chan struct{}),
		exited:         make(chan struct{}),
		pumped:         make(chan struct{}),
		writes:         newWriteQueue(ptmx),
		emu:            emu,
		sized:          pty.Winsize{Cols: uint16(cols), Rows: uint16(rows)},
		lastScroll:     -1,
		lastScrollback: -1,
		emuDirty:       true,
		scrollback:     scrollbackLines,
		queued:         map[int]input{},
	}
	s.gfx = newGraphics(emu, func(b []byte) { emu.SendText(string(b)) }, func() (int, int) { return s.cellW, s.cellH })
	emu.SetCallbacks(vt.Callbacks{
		Bell:        s.ring,
		Title:       func(title string) { s.title = title },
		EnableMode:  func(mode ansi.Mode) { s.setMode(mode, true) },
		DisableMode: func(mode ansi.Mode) { s.setMode(mode, false) },
		CursorStyle: func(vt.CursorStyle, bool) { s.styled = true },
	})
	emu.RegisterOscHandler(52, s.clipboardWrite)

	emu.RegisterCsiHandler('t', s.windowReport)
	if colors != nil {
		s.applyProfile(*colors)
	}

	go s.writes.run()
	go s.pumpInput()
	go s.readOutput()
	return s, nil
}

func (s *Session) setMode(mode ansi.Mode, enabled bool) {
	s.mouse.set(mode, enabled)
	switch mode {
	case ansi.ModeBracketedPaste:
		s.bracketed = enabled
	case ansi.ModeCursorKeys:
		s.cursorKeys = enabled
	case ansi.ModeSynchronizedOutput:
		s.syncSince = time.Time{}
		if enabled {
			s.syncSince = time.Now()
			return
		}
		if s.flushTimer != nil && s.flushTimer.Stop() {
			s.flushTimer = nil
			s.scheduled = false
			s.scheduleLocked()
		}
	}
}

// Only the write half of OSC 52: a program may fill the clipboard but never read it.
func (s *Session) clipboardWrite(data []byte) bool {
	parts := bytes.SplitN(data, []byte(";"), 3)
	if len(parts) != 3 || len(parts[2]) > maxClipboardBytes*4/3 {
		return true
	}
	text, err := base64.StdEncoding.DecodeString(string(parts[2]))
	if err != nil {
		return true
	}
	value := string(text)
	s.clipboard = &value
	return true
}

// XTWINOPS size reports, which image tools use to learn the cell size.
func (s *Session) windowReport(params ansi.Params) bool {
	op, _, _ := params.Param(0, 0)
	width, height := s.emu.Width(), s.emu.Height()
	switch {
	case op == 14 && s.cellW > 0 && s.cellH > 0:
		s.emu.SendText(fmt.Sprintf("\x1b[4;%d;%dt", height*s.cellH, width*s.cellW))
	case op == 16 && s.cellW > 0 && s.cellH > 0:
		s.emu.SendText(fmt.Sprintf("\x1b[6;%d;%dt", s.cellH, s.cellW))
	case op == 18:
		s.emu.SendText(fmt.Sprintf("\x1b[8;%d;%dt", height, width))
	default:
		return false
	}
	return true
}

func clampSize(cols, rows int) (int, int) {
	return min(max(cols, 2), maxCols), min(max(rows, 1), maxRows)
}

func (s *Session) pumpInput() {
	defer close(s.pumped)
	buf := make([]byte, inputPumpChunkBytes)
	for {
		n, err := s.emu.Read(buf)
		if n > 0 {
			if !s.writes.push(bytes.Clone(buf[:n])) {
				log.Warnf("terminal: input queue full, dropping %d bytes", n)
			}
		}
		if err != nil {
			return
		}
		select {
		case <-s.done:
			return
		default:
		}
	}
}

func (s *Session) readOutput() {
	buf := make([]byte, 32*1024)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			s.mu.Lock()
			if !s.closed {
				before := s.historyLocked()
				s.gfx.feed(buf[:n])
				s.emuDirty = true
				after := s.historyLocked()
				if s.scroll > 0 && after > before {
					s.scroll = min(s.scroll+(after-before), after)
				}
				s.scheduleLocked()
			}
			theme, restyled := s.applyRestyleLocked()
			s.mu.Unlock()
			if restyled {
				s.publishEvent(theme)
			}
		}
		if err != nil {
			return
		}
	}
}

func (s *Session) publishEvent(event any) {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	s.publish(s.topic, event)
}

func (s *Session) wait(onExit func()) {
	_ = s.cmd.Wait()
	s.exitOnce.Do(func() { close(s.exited) })
	s.Close()
	s.publishEvent(map[string]any{"exited": true})
	onExit()
}

func (s *Session) escalateKill(pid int) {
	timer := time.NewTimer(closeKillTimeout)
	defer timer.Stop()
	select {
	case <-s.exited:
	case <-timer.C:
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}

func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	// Close the thread-safe pipe writer directly so pumpInput unblocks without racing vt.Emulator.closed.
	if closer, ok := s.emu.InputPipe().(io.Closer); ok {
		_ = closer.Close()
	}
	s.mu.Unlock()

	s.inputMu.Lock()
	if s.gapTimer != nil {
		s.gapTimer.Stop()
		s.gapTimer = nil
	}
	s.queued = nil
	s.inputMu.Unlock()

	close(s.done)
	if s.cmd.Process != nil {
		select {
		case <-s.exited:
		default:
			pid := s.cmd.Process.Pid
			_ = syscall.Kill(-pid, syscall.SIGHUP)
			go s.escalateKill(pid)
		}
	}
	s.writes.close()
	_ = s.pty.Close()
	<-s.pumped

	s.mu.Lock()
	_ = s.emu.Close()
	s.mu.Unlock()
}

func (s *Session) scheduleLocked() {
	if s.scheduled || s.closed {
		return
	}
	delay := frameInterval - time.Since(s.lastFlush)
	if !s.syncSince.IsZero() && time.Since(s.syncSince) < syncTimeout {
		delay = frameInterval
	}
	s.scheduled = true
	if delay <= 0 {
		go s.flush()
		return
	}
	s.flushTimer = time.AfterFunc(delay, s.flush)
}

// RequestSnapshot forces an immediate full frame and graphics resync for a newly attached subscriber.
func (s *Session) RequestSnapshot() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.rows = nil
	s.gfx.resync()
	s.lastCursor = cursor{X: -1}
	s.lastScroll = -1
	s.lastScrollback = -1
	s.searchDirty = true
	s.lastFlush = time.Time{}
	if s.flushTimer != nil && s.flushTimer.Stop() {
		s.flushTimer = nil
		s.scheduled = false
	}
	s.scheduleLocked()
	return true
}

func (s *Session) flush() {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	s.mu.Lock()
	s.scheduled = false
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	if s.closed {
		s.mu.Unlock()
		return
	}
	if !s.syncSince.IsZero() && time.Since(s.syncSince) < syncTimeout {
		s.scheduled = true
		s.flushTimer = time.AfterFunc(frameInterval, s.flush)
		s.mu.Unlock()
		return
	}
	snap, changed := s.snapshotLocked()
	if changed {
		s.lastFlush = time.Now()
	}
	s.mu.Unlock()
	if changed {
		s.publish(s.topic, encodeFrame(snap))
	}
}

func (s *Session) frameLocked() (frame, bool) {
	snap, changed := s.snapshotLocked()
	return encodeFrame(snap), changed
}

func shiftSlice[T any](items []T, shift int) []T {
	next := make([]T, len(items))
	if shift > 0 {
		copy(next, items[shift:])
		return next
	}
	copy(next[-shift:], items)
	return next
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func hashRuns(runs []run) uint64 {
	if len(runs) == 0 {
		return 0
	}
	const prime uint64 = 1099511628211
	var h uint64 = 14695981039346656037
	mix := func(v uint64) {
		h ^= v
		h *= prime
	}
	mixStr := func(s string) {
		mix(uint64(len(s)))
		for i := range len(s) {
			h ^= uint64(s[i])
			h *= prime
		}
	}
	for _, r := range runs {
		mix(uint64(r.X))
		mix(uint64(r.W))
		mix(uint64(r.Attr))
		mix(uint64(r.Underline))
		mixStr(r.Text)
		mixStr(r.Fg)
		mixStr(r.Bg)
		mixStr(r.UnderlineColor)
		mixStr(r.Link)
	}
	if h == 0 {
		return 1
	}
	return h
}

func detectShift(prev, next []uint64) int {
	n := len(next)
	if n < 3 || len(prev) != n {
		return 0
	}
	base := 0
	for y := range n {
		if next[y] != 0 && prev[y] == next[y] {
			base++
		}
	}
	if base >= n*2/3 {
		return 0
	}
	bestShift := 0
	best := max(base+1, max(3, n/4)-1)
	for d := -(n - 1); d < n; d++ {
		if d == 0 {
			continue
		}
		lo := max(0, -d)
		hi := min(n, n-d)
		if hi-lo <= best {
			continue
		}
		matches := 0
		for y := lo; y < hi; y++ {
			if next[y] != 0 && prev[y+d] == next[y] {
				matches++
			}
		}
		if matches > best || (matches == best && bestShift != 0 && absInt(d) < absInt(bestShift)) {
			best = matches
			bestShift = d
		}
	}
	return bestShift
}

func (s *Session) snapshotLocked() (frameSnapshot, bool) {
	width, height := s.emu.Width(), s.emu.Height()
	history := s.historyLocked()
	alt := s.emu.IsAltScreen()
	s.scroll = min(max(s.scroll, 0), history)
	top := history - s.scroll
	shift := 0
	canDetectShift := false
	switch {
	case len(s.rows) != height:
		s.rows = make([][]run, height)
		s.rowHashes = make([]uint64, height)
		s.emuDirty = true
	case alt != s.lastAlt:
		s.emuDirty = true
	default:
		switch delta := top - s.lastTop; {
		case delta == 0:
			canDetectShift = s.emuDirty
		case delta > -height && delta < height:
			shift = delta
			s.rows = shiftSlice(s.rows, shift)
			s.rowHashes = shiftSlice(s.rowHashes, shift)
		default:
			s.emuDirty = true
		}
	}

	var dirty []pendingLine
	switch {
	case canDetectShift:
		nextRows := make([][]run, height)
		nextHashes := make([]uint64, height)
		for y := range height {
			nextRows[y] = rowRuns(width, s.lineSource(top+y, history), s.emu.IndexedColor)
			nextHashes[y] = hashRuns(nextRows[y])
		}
		if detected := detectShift(s.rowHashes, nextHashes); detected != 0 {
			shift = detected
			s.rows = shiftSlice(s.rows, shift)
			s.rowHashes = shiftSlice(s.rowHashes, shift)
		}
		for y := range height {
			if s.rows[y] != nil && s.rowHashes[y] == nextHashes[y] && slices.Equal(nextRows[y], s.rows[y]) {
				continue
			}
			s.rows[y] = nextRows[y]
			s.rowHashes[y] = nextHashes[y]
			dirty = append(dirty, pendingLine{y: y, runs: nextRows[y]})
		}
	default:
		for y := range height {
			if !s.emuDirty && s.rows[y] != nil {
				continue
			}
			runs := rowRuns(width, s.lineSource(top+y, history), s.emu.IndexedColor)
			if s.rows[y] != nil && slices.Equal(runs, s.rows[y]) {
				continue
			}
			s.rows[y] = runs
			s.rowHashes[y] = hashRuns(runs)
			dirty = append(dirty, pendingLine{y: y, runs: runs})
		}
	}
	s.emuDirty = false
	s.lastTop = top
	s.lastAlt = alt

	position := s.emu.CursorPosition()
	current := cursor{X: position.X, Y: position.Y + s.scroll, Visible: !s.emu.CursorHidden() && s.scroll == 0}
	if s.styled {
		style, blink := s.emu.CursorStyle()
		current.Shape, current.Blink = cursorShapes[style], blink
	}
	mouse := s.mouse.level()
	images, imagesChanged := s.gfx.frame(history-s.scroll, height)
	clipboard := s.clipboard
	s.clipboard = nil
	scrollChanged := s.scroll != s.lastScroll || history != s.lastScrollback
	var found []match
	switch {
	case s.search.query == "":
		found = nil
	case len(dirty) > 0 || scrollChanged || s.searchDirty:
		found = s.visibleMatchesLocked(history, height)
	default:
		found = s.lastFound
	}
	s.searchDirty = false
	rang := s.rang
	s.rang = false
	changed := len(dirty) > 0 || imagesChanged || clipboard != nil || rang || current != s.lastCursor || s.title != s.lastTitle || mouse != s.lastMouse || scrollChanged || !slices.Equal(found, s.lastFound)
	if changed {
		s.frameSeq++
	}
	s.lastCursor = current
	s.lastTitle = s.title
	s.lastMouse = mouse
	s.lastScroll = s.scroll
	s.lastScrollback = history
	s.lastFound = found
	return frameSnapshot{
		frame: frame{Seq: s.frameSeq, Shift: shift, Cols: width, Rows: height, Cursor: current, Scroll: s.scroll, Scrollback: history, Title: s.title, Mouse: mouse, Images: images.Images, Dropped: images.Dropped, Placements: images.Placements, Clipboard: clipboard, Matches: found, Bell: rang},
		dirty: dirty,
	}, changed
}

func (s *Session) lineSource(index, history int) func(x int) *uv.Cell {
	if index < history {
		return func(x int) *uv.Cell { return s.emu.ScrollbackCellAt(x, index) }
	}
	row := index - history
	return func(x int) *uv.Cell { return s.emu.CellAt(x, row) }
}

func inputBytes(in input) int {
	if len(in.text) == 0 {
		return 0
	}
	return len(in.text) + pasteEnvelopeBytes
}

func sanitizeBracketedPaste(text string) string {
	if strings.IndexByte(text, 0x1b) < 0 && strings.IndexByte(text, 0x9b) < 0 {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == 0x1b, r == 0x009b, r == utf8.RuneError && size == 1 && text[i] == 0x9b:
		default:
			out.WriteString(text[i : i+size])
		}
		i += size
	}
	return out.String()
}

// Input arrives on concurrent request goroutines; seq restores the order the keys were typed in.
func (s *Session) Input(seq int, in input) error {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if s.queued == nil || seq < s.nextSeq {
		return nil
	}
	if len(in.text) > maxWriteQueueBytes {
		return errors.New("terminal input buffer full")
	}
	if need := inputBytes(in); need > 0 {
		pending := inputPumpChunkBytes + need
		for k, queued := range s.queued {
			if k == seq {
				continue
			}
			pending += inputBytes(queued)
		}
		if !s.writes.canAccept(pending) {
			return errors.New("terminal input buffer full")
		}
	}
	s.queued[seq] = in
	if len(s.queued) > maxQueuedInputs {
		s.advanceToMinSeqLocked()
	}
	s.drainInputLocked()
	return nil
}

func (s *Session) advanceToMinSeqLocked() {
	first := true
	minSeq := 0
	for k := range s.queued {
		if first || k < minSeq {
			minSeq = k
			first = false
		}
	}
	if !first {
		s.nextSeq = minSeq
	}
}

func (s *Session) drainInputLocked() {
	for {
		next, ok := s.queued[s.nextSeq]
		if !ok {
			break
		}
		delete(s.queued, s.nextSeq)
		s.nextSeq++
		s.apply(next)
	}
	if len(s.queued) == 0 {
		if s.gapTimer != nil {
			s.gapTimer.Stop()
			s.gapTimer = nil
		}
		return
	}
	if s.gapTimer == nil {
		s.gapTimer = time.AfterFunc(inputGapTimeout, s.recoverInputGap)
	}
}

func (s *Session) recoverInputGap() {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	s.gapTimer = nil
	if len(s.queued) == 0 {
		return
	}
	s.advanceToMinSeqLocked()
	s.drainInputLocked()
}

func (s *Session) apply(in input) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if in.mouse != "" {
		s.sendMouse(mouseEventOf(in))
		return
	}
	s.userInput = true
	s.jumpToBottomLocked()
	if in.paste {
		text := in.text
		if s.bracketed {
			text = sanitizeBracketedPaste(text)
		}
		s.emu.Paste(text)
		return
	}
	sendKey(s.emu, in.key, in.text, in.mods)
}

func (s *Session) sendMouse(event uv.MouseEvent) {
	switch {
	case event == nil:
	case s.mouse.pixels && s.cellW > 0 && s.cellH > 0:
		if s.mouse.level() > 0 {
			s.emu.SendText(pixelMouse(event, s.cellW, s.cellH))
		}
	default:
		s.emu.SendMouse(event)
	}
}

var cursorShapes = map[vt.CursorStyle]string{vt.CursorBlock: "block", vt.CursorUnderline: "underline", vt.CursorBar: "bar"}

// Programs that ask for focus events (mode 1004) learn when the view gains or loses focus.
func (s *Session) Focus(focused bool) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.focused = focused
	switch {
	case focused:
		s.emu.Focus()
	default:
		s.emu.Blur()
	}
	theme, restyled := s.applyRestyleLocked()
	s.mu.Unlock()
	if restyled {
		s.publishEvent(theme)
	}
}

// A new look waits until the shell sits at a prompt or the view has focus, so a running program never changes colours under itself.
func (s *Session) Restyle(profile termtheme.Profile) {
	s.mu.Lock()
	s.restyle = &profile
	theme, restyled := s.applyRestyleLocked()
	s.mu.Unlock()
	if restyled {
		s.publishEvent(theme)
	}
}

func (s *Session) applyRestyleLocked() (map[string]any, bool) {
	switch {
	case s.restyle == nil, s.closed:
		return nil, false
	case !s.focused && !s.shellIdle():
		return nil, false
	}
	profile := *s.restyle
	s.restyle = nil
	s.applyProfile(profile)
	s.rows = nil
	s.scheduleLocked()
	return map[string]any{"theme": map[string]any{"colors": colorsPayload(profile), "behavior": behaviorPayload(profile)}}, true
}

func (s *Session) jumpToBottomLocked() {
	if s.scroll == 0 {
		return
	}
	s.scroll = 0
	s.scheduleLocked()
}

// The cell size is in pixels. Programs that report the mouse in pixels need it to find the cell.
func (s *Session) Resize(cols, rows, cellW, cellH int) {
	cols, rows = clampSize(cols, rows)
	cellW, cellH = min(max(cellW, 0), maxCellPixels), min(max(cellH, 0), maxCellPixels)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	size := pty.Winsize{Cols: uint16(cols), Rows: uint16(rows), X: uint16(cols * cellW), Y: uint16(rows * cellH)}
	gridChanged := cols != s.emu.Width() || rows != s.emu.Height()
	if !gridChanged && size == s.sized {
		return
	}
	if gridChanged {
		s.emu.Resize(cols, rows)
		s.emu.SetScrollbackSize(scrollbackCap(s.scrollback, cols))
		s.rows = nil
		s.searchDirty = true
	}
	if size != s.sized {
		s.cellW, s.cellH, s.sized = cellW, cellH, size
		_ = pty.Setsize(s.pty, &size)
	}
	s.gfx.resync()
	s.lastCursor = cursor{X: -1}
	s.scheduleLocked()
}

func (s *Session) Scroll(lines int) {
	s.mu.Lock()
	if s.closed || lines == 0 {
		s.mu.Unlock()
		return
	}
	if s.emu.IsAltScreen() {
		steps := min(lines, maxRows)
		seq := "\x1b[A"
		if s.cursorKeys {
			seq = "\x1bOA"
		}
		if lines < 0 {
			steps = -max(lines, -maxRows)
			seq = "\x1b[B"
			if s.cursorKeys {
				seq = "\x1bOB"
			}
		}
		s.emu.SendText(strings.Repeat(seq, steps))
		s.mu.Unlock()
		return
	}
	history := s.historyLocked()
	cur := min(max(s.scroll, 0), history)
	var next int
	switch {
	case lines > history-cur:
		next = history
	case lines < -cur:
		next = 0
	default:
		next = cur + lines
	}
	if next == s.scroll {
		s.mu.Unlock()
		return
	}
	s.scroll = next
	if s.flushTimer != nil && s.flushTimer.Stop() {
		s.flushTimer = nil
		s.scheduled = false
	}
	s.mu.Unlock()
	s.flush()
}

// Only an idle shell is told to cd, so nothing gets typed into a running program.
func (s *Session) FollowDirectory(dir string) bool {
	if !s.follow || !filepath.IsAbs(dir) || hasControl(dir) {
		return false
	}
	target, isRemote := s.remoteAt(dir)
	s.mu.Lock()
	currentRemote := s.remoteKey
	s.mu.Unlock()
	switch {
	case s.inRemote() && (!isRemote || currentRemote != target.key()):
		return (isRemote || isDir(dir)) && s.leaveRemote(dir)
	case isRemote:
		return isDir(dir) && s.followRemote(target)
	case !isDir(dir) || !s.shellIdle() || s.shellCwd() == filepath.Clean(dir):
		return false
	}
	return s.send(cdCommand(dir), "", "")
}

func (s *Session) remoteAt(dir string) (remote, bool) {
	s.mu.Lock()
	roots := s.mountRoots
	s.mu.Unlock()
	if roots == nil {
		roots = defaultMountRoots()
	}
	return parseRemoteIn(dir, roots)
}

func (s *Session) inRemote() bool {
	s.mu.Lock()
	remote := s.remoteKey != ""
	s.mu.Unlock()
	return remote && !s.shellIdle() && commandName(s.foreground()) == "ssh"
}

// Ends the ssh session when its shell sits at a prompt, then follows the folder from the local shell.
func (s *Session) leaveRemote(dir string) bool {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	ready, waiting := s.bracketed && !s.emu.IsAltScreen(), s.leaving
	if ready || waiting {
		s.pending = dir
	}
	s.leaving = s.leaving || ready
	key, path := s.remoteKey, s.remoteDir
	s.mu.Unlock()
	switch {
	case waiting:
		return true
	case !ready || !s.send(leaveCommand, key, path):
		return false
	}
	go s.followAfterLeaving()
	return true
}

func (s *Session) followAfterLeaving() {
	defer func() {
		s.mu.Lock()
		s.leaving, s.pending = false, ""
		s.mu.Unlock()
	}()
	for range leaveAttempts {
		select {
		case <-s.done:
			return
		case <-time.After(leavePoll):
		}
		if !s.shellIdle() {
			continue
		}
		s.mu.Lock()
		dir := s.pending
		s.remoteKey, s.remoteDir, s.leaving = "", "", false
		s.mu.Unlock()
		s.FollowDirectory(dir)
		return
	}
}

// An idle local shell logs in over ssh. Once logged in, moving around the same server cd's the remote shell,
// which is only done at a prompt: a shell reading a line has bracketed paste on.
func (s *Session) followRemote(target remote) bool {
	if s.shellIdle() {
		return s.send(sshCommand(target), target.key(), target.dir)
	}
	s.mu.Lock()
	moves := !s.closed && s.remoteKey == target.key() && s.remoteDir != target.dir && s.bracketed && !s.emu.IsAltScreen()
	s.mu.Unlock()
	return moves && commandName(s.foreground()) == "ssh" && s.send(remoteCdCommand(target.dir), target.key(), target.dir)
}

func (s *Session) send(text, remoteKey, remoteDir string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.remoteKey, s.remoteDir = remoteKey, remoteDir
	s.jumpToBottomLocked()
	s.emu.SendText(text)
	return true
}

func (s *Session) foreground() int {
	conn, err := s.pty.SyscallConn()
	if err != nil {
		return -1
	}
	foreground := -1
	_ = conn.Control(func(fd uintptr) {
		if pgrp, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP); err == nil {
			foreground = pgrp
		}
	})
	return foreground
}

func (s *Session) isBracketed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bracketed
}

func (s *Session) canAutoFollowStart() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.remoteKey == "" && !s.userInput
}

// Waits for the newly started shell to finish startup scripts and reach a prompt before connecting over ssh.
func (s *Session) followOnStart(dir string) {
	ticker := time.NewTicker(leavePoll)
	defer ticker.Stop()
	for attempt := range leaveAttempts {
		select {
		case <-s.done:
			return
		case <-ticker.C:
		}
		if !s.canAutoFollowStart() {
			return
		}
		if !s.shellIdle() {
			continue
		}
		if attempt < startBracketedAttempts && !s.isBracketed() {
			continue
		}
		s.FollowDirectory(dir)
		return
	}
}

func (s *Session) shellIdle() bool {
	return s.cmd.Process != nil && s.foreground() == s.cmd.Process.Pid
}

func (s *Session) shellCwd() string {
	if s.cmd.Process == nil {
		return ""
	}
	cwd, _ := os.Readlink("/proc/" + strconv.Itoa(s.cmd.Process.Pid) + "/cwd")
	return cwd
}

func hasControl(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x20 || b == 0x7f {
			return true
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if (r >= 0x80 && r <= 0x9f) || (r == utf8.RuneError && size == 1 && b >= 0x80 && b <= 0x9f) {
			return true
		}
		i += size
	}
	return false
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return filepath.IsAbs(path) && err == nil && info.IsDir()
}

// Ctrl+E Ctrl+U clears whatever was typed at the prompt; the leading space keeps the cd out of shell history.
func cdCommand(dir string) string {
	return "\x05\x15 cd -- " + shellQuote(dir) + "\r"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
