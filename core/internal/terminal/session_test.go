package terminal

import (
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duxlabs-dev/dux-files/core/internal/termtheme"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type published struct {
	mu     sync.Mutex
	exited bool
	theme  map[string]any
	bells  int
}

func (p *published) publish(_ string, data any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch event := data.(type) {
	case frame:
		if event.Bell {
			p.bells++
		}
	case map[string]any:
		switch {
		case event["exited"] == true:
			p.exited = true
		case event["theme"] != nil:
			p.theme, _ = event["theme"].(map[string]any)
		}
	}
}

func (p *published) bellCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bells
}

func (p *published) lastTheme() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.theme
}

func (p *published) hasExited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.exited
}

func screenText(s *Session) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emu.String()
}

func startShell(t *testing.T, events *published) (*Session, string) {
	t.Helper()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	t.Setenv("PS1", "$ ")
	session, err := startSession("terminal:test", []string{shell}, dir, 80, 24, true, nil, events.publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	return session, dir
}

func TestSessionRunsInputInOrder(t *testing.T) {
	session, _ := startShell(t, &published{})

	session.Input(1, input{key: "enter"})
	session.Input(0, input{text: "echo in-$((40+2))-order"})

	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "in-42-order") }, 5*time.Second, 20*time.Millisecond)
}

func TestSessionFollowsOnlyWhenIdle(t *testing.T) {
	session, dir := startShell(t, &published{})
	target := filepath.Join(dir, "it's here")
	require.NoError(t, os.Mkdir(target, 0o755))

	assert.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)
	assert.False(t, session.FollowDirectory(filepath.Join(dir, "missing")))
	assert.True(t, session.FollowDirectory(target))
	assert.Eventually(t, func() bool { return session.shellCwd() == target }, 5*time.Second, 20*time.Millisecond)
	assert.False(t, session.FollowDirectory(target), "already there")

	session.Input(0, input{text: "sleep 5"})
	session.Input(1, input{key: "enter"})
	assert.Eventually(t, func() bool { return !session.shellIdle() }, 5*time.Second, 20*time.Millisecond)
	assert.False(t, session.FollowDirectory(dir), "a running program is never typed into")
}

func TestSessionCloseEndsShell(t *testing.T) {
	events := &published{}
	session, _ := startShell(t, events)

	session.Close()

	assert.Eventually(t, events.hasExited, 5*time.Second, 20*time.Millisecond)
}

func TestSessionReportsMouseInPixelsWhenAsked(t *testing.T) {
	script := `printf '\033[?1003h\033[?1016h'; stty raw -echo; head -c 12 | od -An -c; sleep 5`
	session, err := startSession("terminal:pixels", []string{"sh", "-c", script}, t.TempDir(), 80, 24, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	session.Resize(80, 24, 10, 20)
	require.Eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.mouse.pixels && session.mouse.level() == 3
	}, 5*time.Second, 20*time.Millisecond)

	session.Input(0, input{mouse: "move", x: 2, y: 1, button: "none"})

	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "3   5   ;   2   6   ;   3   1   M") }, 5*time.Second, 20*time.Millisecond, screenText(session))
}

func frameOf(s *Session) frame {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, _ := s.frameLocked()
	return f
}

type clipboards struct {
	mu   sync.Mutex
	seen []string
}

func (c *clipboards) publish(_ string, data any) {
	f, ok := data.(frame)
	if !ok || f.Clipboard == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, *f.Clipboard)
}

func (c *clipboards) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.seen...)
}

func TestSessionPassesClipboardWritesOnly(t *testing.T) {
	seen := &clipboards{}
	session, err := startSession("terminal:clip", []string{"sh", "-c", `printf '\033]52;c;aGVsbG8=\033\\'; sleep 0.3; printf '\033]52;c;?\033\\'; sleep 5`}, t.TempDir(), 80, 24, false, nil, seen.publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)

	require.Eventually(t, func() bool { return len(seen.all()) > 0 }, 5*time.Second, 20*time.Millisecond)

	time.Sleep(500 * time.Millisecond)
	assert.Equal(t, []string{"hello"}, seen.all(), "a read request is ignored")
}

func TestSessionReportsTheCursorAProgramPicked(t *testing.T) {
	session, err := startSession("terminal:cursor", []string{"sh", "-c", `sleep 0.3; printf '\033[6 q'; sleep 5`}, t.TempDir(), 80, 24, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	assert.Empty(t, frameOf(session).Cursor.Shape, "the terminal's own setting applies until a program picks one")

	require.Eventually(t, func() bool { return frameOf(session).Cursor.Shape == "bar" }, 5*time.Second, 20*time.Millisecond)

	assert.False(t, frameOf(session).Cursor.Blink)
}

func TestSessionHoldsFramesDuringSynchronizedOutput(t *testing.T) {
	session, err := startSession("terminal:sync", []string{"sh", "-c", `printf '\033[?2026hhalf'; sleep 5`}, t.TempDir(), 80, 24, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	require.Eventually(t, func() bool { return strings.Contains(screenText(session), "half") }, 5*time.Second, 20*time.Millisecond)

	session.mu.Lock()
	held := !session.syncSince.IsZero()
	session.mu.Unlock()

	assert.True(t, held)
}

func TestSessionInputQueueRecoversFromMissingSeq(t *testing.T) {
	session, _ := startShell(t, &published{})
	require.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)

	// Skip seq 0 and push maxQueuedInputs+1 entries so the queue advances past the gap.
	for i := 1; i <= maxQueuedInputs; i++ {
		session.Input(i, input{})
	}
	session.Input(maxQueuedInputs+1, input{text: "echo gap-ok\r"})

	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "gap-ok") }, 5*time.Second, 20*time.Millisecond)
}

func TestSessionInputGapRecoversAfterTimeout(t *testing.T) {
	session, _ := startShell(t, &published{})
	require.Eventually(t, session.shellIdle, 5*time.Second, 20*time.Millisecond)

	// Skip seq 0 and send only one entry; the gap timer must drain it without waiting for 64 inputs.
	require.NoError(t, session.Input(1, input{text: "echo timer-ok\r"}))

	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "timer-ok") }, 2*time.Second, 20*time.Millisecond)
}

func TestSessionInputRejectsOversizedPaste(t *testing.T) {
	session, _ := startShell(t, &published{})
	err := session.Input(0, input{text: strings.Repeat("a", maxWriteQueueBytes), paste: true})
	assert.ErrorContains(t, err, "input buffer full")
}

func TestSessionInputRejectsOutOfOrderPastesExceedingCap(t *testing.T) {
	session, _ := startShell(t, &published{})
	chunk := strings.Repeat("a", 3<<20)
	require.NoError(t, session.Input(1, input{text: chunk, paste: true}))
	err := session.Input(2, input{text: chunk, paste: true})
	assert.ErrorContains(t, err, "input buffer full")
}

func TestSanitizeBracketedPasteStripsEscapeAndKeepsUTF8(t *testing.T) {
	assert.Equal(t, "plain text\r\n", sanitizeBracketedPaste("plain text\r\n"))
	assert.Equal(t, "hi[201~id\r201~200~", sanitizeBracketedPaste("hi\x1b[201~id\r\u009b201~\x9b200~"))
	assert.Equal(t, "[[201~201~", sanitizeBracketedPaste("\x1b[\x1b[201~201~"))
	assert.Equal(t, "Люди ⛄", sanitizeBracketedPaste("Люди ⛄"))
	assert.Equal(t, "Люди[201~⛄", sanitizeBracketedPaste("Люди\x1b[201~⛄"))
}

func TestSessionBracketedPasteSanitizesBreakout(t *testing.T) {
	script := `printf '\033[?2004h'; stty raw -echo; head -c 21 | od -An -tx1 | tr -d '\n '; echo; sleep 5`
	session, err := startSession("terminal:paste", []string{"sh", "-c", script}, t.TempDir(), 80, 24, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	require.Eventually(t, session.isBracketed, 5*time.Second, 20*time.Millisecond)

	require.NoError(t, session.Input(0, input{text: "hi\x1b[201~ok", paste: true}))

	assert.Eventually(t, func() bool {
		return strings.Contains(screenText(session), "1b5b3230307e68695b3230317e6f6b1b5b3230317e")
	}, 5*time.Second, 20*time.Millisecond)
}

func TestWriteQueueBoundsRetainedBytes(t *testing.T) {
	q := newWriteQueue(nil)
	assert.True(t, q.push(make([]byte, maxWriteQueueBytes)))
	assert.False(t, q.push([]byte("x")), "queue rejects chunk past byte cap")
	q.close()
	assert.False(t, q.push([]byte("y")))
}

func TestSessionAttachReplaysSnapshotAndExitsMissing(t *testing.T) {
	var mu sync.Mutex
	var gotFrames []frame
	var gotExited []string
	mgr := NewManager(func(topic string, data any) {
		mu.Lock()
		defer mu.Unlock()
		switch v := data.(type) {
		case frame:
			gotFrames = append(gotFrames, v)
		case map[string]any:
			if v["exited"] == true {
				gotExited = append(gotExited, topic)
			}
		}
	}, false, false)
	t.Cleanup(mgr.Close)

	mgr.Attach([]string{"terminal:999", "unrelated"})
	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(gotExited) == 1 && gotExited[0] == "terminal:999"
	}, 2*time.Second, 10*time.Millisecond)

	shell, err := exec.LookPath("sh")
	require.NoError(t, err)
	s, err := startSession("terminal:1", []string{shell, "-c", "printf hello; sleep 5"}, t.TempDir(), 40, 10, false, nil, mgr.publish)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	mgr.mu.Lock()
	mgr.sessions["1"] = s
	mgr.mu.Unlock()

	mgr.Attach([]string{"terminal:1"})
	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(gotFrames) > 0 && gotFrames[len(gotFrames)-1].Seq > 0
	}, 2*time.Second, 10*time.Millisecond)
}

func TestPayloadsRejectNonFiniteFloats(t *testing.T) {
	profile := termtheme.Profile{Opacity: math.NaN(), FontSize: math.Inf(1), WheelLines: math.Inf(-1)}
	_, err := json.Marshal(colorsPayload(profile))
	assert.NoError(t, err)
	_, err = json.Marshal(behaviorPayload(profile))
	assert.NoError(t, err)
	assert.Equal(t, float64(1), colorsPayload(profile)["opacity"])
	assert.Equal(t, float64(0), behaviorPayload(profile)["fontSize"])
	assert.Equal(t, float64(0), behaviorPayload(profile)["wheelLines"])
}

func TestSessionScrollClampsAndSkipsBoundaryFlush(t *testing.T) {
	session, err := startSession("terminal:scroll-clamp", []string{"sh", "-c", "printf ready; sleep 5"}, t.TempDir(), 40, 10, false, nil, (&published{}).publish)
	require.NoError(t, err)
	t.Cleanup(session.Close)
	require.Eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return strings.Contains(session.emu.String(), "ready") && !session.scheduled
	}, 2*time.Second, 10*time.Millisecond)

	session.Scroll(-5)
	session.Scroll(math.MaxInt)
	session.mu.Lock()
	assert.Equal(t, 0, session.scroll)
	assert.False(t, session.scheduled, "scrolling at empty boundary does not schedule a flush")
	session.mu.Unlock()
}

func TestSessionAltScreenScrollHandlesMinInt(t *testing.T) {
	// Each KeyDown arrow emits 3 bytes (\x1b[B); maxRows * 3 = 600 bytes.
	script := `printf '\033[?1049h'; stty raw -echo; head -c 600 | wc -c; sleep 5`
	session, err := startSession("terminal:alt-scroll", []string{"sh", "-c", script}, t.TempDir(), 40, 10, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	require.Eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.emu.IsAltScreen()
	}, 5*time.Second, 20*time.Millisecond)

	session.Scroll(math.MinInt)

	assert.Eventually(t, func() bool { return strings.Contains(screenText(session), "600") }, 5*time.Second, 20*time.Millisecond)
}

func TestSessionFollowDirectoryRejectsControlCharacters(t *testing.T) {
	session, dir := startShell(t, &published{})
	require.Eventually(t, func() bool {
		return session.shellIdle() && strings.Contains(screenText(session), "$")
	}, 5*time.Second, 20*time.Millisecond)
	marker := filepath.Join(dir, "pwned")
	before := screenText(session)

	badNames := []string{
		"a\x15touch pwned\r",
		"a'\ntouch pwned\n'",
		"a\x03touch pwned\r",
		"a\x1b[31m",
		"a\x7fb",
		"a\u0085b",
		"a\u009bb",
		"a\x9bb",
	}
	for _, name := range badNames {
		bad := filepath.Join(dir, name)
		require.NoError(t, os.Mkdir(bad, 0o755))
		assert.False(t, session.FollowDirectory(bad), "must reject control characters: %q", name)
	}
	remoteBad := filepath.Join(t.TempDir(), "sftp:host=box,user=me", "x\nid")
	require.NoError(t, os.MkdirAll(remoteBad, 0o755))
	session.mu.Lock()
	session.mountRoots = []string{filepath.Dir(filepath.Dir(remoteBad))}
	session.mu.Unlock()
	assert.False(t, session.FollowDirectory(remoteBad), "must reject control characters in remote path")
	assert.Equal(t, dir, session.shellCwd())
	assert.NoFileExists(t, marker)
	assert.Equal(t, before, screenText(session), "rejected path writes nothing to the pty")

	utf8Dir := filepath.Join(dir, "Люди")
	require.NoError(t, os.Mkdir(utf8Dir, 0o755))
	assert.True(t, session.FollowDirectory(utf8Dir), "valid UTF-8 with 0x80-0x9f continuation bytes is allowed")
	assert.Eventually(t, func() bool { return session.shellCwd() == utf8Dir }, 5*time.Second, 20*time.Millisecond)
}

func TestSessionWindowReportAnswersCellCountWithoutCellPixels(t *testing.T) {
	// \x1b[8;10;40t is 10 bytes.
	script := `stty raw -echo; printf '\033[14t\033[16t\033[18t'; head -c 10 | od -An -tc; sleep 5`
	session, err := startSession("terminal:winop", []string{"sh", "-c", script}, t.TempDir(), 40, 10, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)

	assert.Eventually(t, func() bool {
		return strings.Contains(screenText(session), "033   [   8   ;   1   0   ;   4   0   t")
	}, 5*time.Second, 20*time.Millisecond, screenText(session))
}

func TestSessionCloseEscalatesToSIGKILL(t *testing.T) {
	events := &published{}
	script := `trap '' HUP; printf armed; while :; do sleep 1; done`
	session, err := startSession("terminal:sigkill", []string{"sh", "-c", script}, t.TempDir(), 40, 10, false, nil, events.publish)
	require.NoError(t, err)
	go session.wait(func() {})
	require.Eventually(t, func() bool { return strings.Contains(screenText(session), "armed") }, 5*time.Second, 20*time.Millisecond)

	session.Close()

	assert.Eventually(t, events.hasExited, 5*time.Second, 50*time.Millisecond)
}

func TestSessionScrollEmitsShiftDelta(t *testing.T) {
	script := `i=1; while [ $i -le 30 ]; do echo "row-$i"; i=$((i+1)); done; echo done; sleep 5`
	session, err := startSession("terminal:shift", []string{"sh", "-c", script}, t.TempDir(), 40, 10, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	require.Eventually(t, func() bool { return strings.Contains(screenText(session), "done") }, 5*time.Second, 20*time.Millisecond)

	// Wait for any scheduled flush so snapshot baselines are settled.
	require.Eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return !session.scheduled
	}, 2*time.Second, 10*time.Millisecond)

	session.mu.Lock()
	session.scroll = 3
	up, changed := session.snapshotLocked()
	session.scroll = 1
	down, changedDown := session.snapshotLocked()
	session.mu.Unlock()

	require.True(t, changed)
	assert.Equal(t, -3, up.frame.Shift)
	require.Len(t, up.dirty, 3)
	assert.Equal(t, []int{0, 1, 2}, []int{up.dirty[0].y, up.dirty[1].y, up.dirty[2].y})

	require.True(t, changedDown)
	assert.Equal(t, 2, down.frame.Shift)
	require.Len(t, down.dirty, 2)
	assert.Equal(t, []int{8, 9}, []int{down.dirty[0].y, down.dirty[1].y})
}

func TestSessionScrollJumpAtLeastHeightAndFlushesInline(t *testing.T) {
	var mu sync.Mutex
	var frames []frame
	publish := func(_ string, data any) {
		f, ok := data.(frame)
		if !ok {
			return
		}
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
	}
	script := `i=1; while [ $i -le 40 ]; do echo "row-$i"; i=$((i+1)); done; echo done; sleep 5`
	session, err := startSession("terminal:jump", []string{"sh", "-c", script}, t.TempDir(), 40, 10, false, nil, publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	require.Eventually(t, func() bool { return strings.Contains(screenText(session), "done") }, 5*time.Second, 20*time.Millisecond)
	require.Eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return !session.scheduled && len(session.rows) == 10
	}, 2*time.Second, 10*time.Millisecond)

	mu.Lock()
	before := len(frames)
	mu.Unlock()

	session.Scroll(12)
	session.Scroll(-1)

	mu.Lock()
	got := append([]frame(nil), frames[before:]...)
	mu.Unlock()
	require.Len(t, got, 2, "each scroll flushes inline without waiting for frameInterval")
	assert.Equal(t, 0, got[0].Shift)
	assert.Len(t, got[0].Lines, 10, "jumping by at least the viewport height refreshes every row")
	assert.Equal(t, 1, got[1].Shift)
	assert.Len(t, got[1].Lines, 1)
}

func TestDetectShiftAndAltScreenAppCursorKeys(t *testing.T) {
	row := func(text string) []run { return []run{{X: 0, W: len(text), Text: text}} }
	prev := make([]uint64, 10)
	next := make([]uint64, 10)
	for i := range 9 {
		prev[i] = hashRuns(row("line-" + string(rune('a'+i))))
		next[i] = hashRuns(row("line-" + string(rune('a'+i+3))))
	}
	prev[9] = hashRuns(row(":"))
	next[9] = hashRuns(row(":"))
	assert.Equal(t, 3, detectShift(prev, next))
	assert.Equal(t, 0, detectShift(prev, prev))
	assert.Equal(t, 0, detectShift(make([]uint64, 10), make([]uint64, 10)))

	// Alt-screen with DECCKM (?1h) enabled sends batched SS3 sequences (\x1bOB * 3 = 9 bytes).
	script := `printf '\033[?1049h\033[?1h'; stty raw -echo; head -c 9 | od -An -tx1; sleep 5`
	session, err := startSession("terminal:decckm", []string{"sh", "-c", script}, t.TempDir(), 40, 10, false, nil, (&published{}).publish)
	require.NoError(t, err)
	go session.wait(func() {})
	t.Cleanup(session.Close)
	require.Eventually(t, func() bool {
		session.mu.Lock()
		defer session.mu.Unlock()
		return session.emu.IsAltScreen() && session.cursorKeys
	}, 5*time.Second, 20*time.Millisecond)

	session.Scroll(-3)

	assert.Eventually(t, func() bool {
		return strings.Contains(strings.Join(strings.Fields(screenText(session)), ""), "1b4f421b4f421b4f42")
	}, 5*time.Second, 20*time.Millisecond)
}
