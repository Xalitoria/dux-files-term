package terminal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/vt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type graphicsRig struct {
	g       *graphics
	emu     *vt.Emulator
	replies []string
}

func newRig(cols, rows int) *graphicsRig {
	emu := vt.NewEmulator(cols, rows)
	emu.SetScrollbackSize(100)
	rig := &graphicsRig{emu: emu}
	rig.g = newGraphics(emu, func(b []byte) { rig.replies = append(rig.replies, string(b)) }, func() (int, int) { return 10, 20 })
	return rig
}

func apc(keys string, payload []byte) string {
	return "\x1b_G" + keys + ";" + base64.StdEncoding.EncodeToString(payload) + "\x1b\\"
}

func pixels(w, h int) []byte {
	return bytes.Repeat([]byte{200, 100, 50}, w*h)
}

func (r *graphicsRig) placements(t *testing.T, scroll int) []placementView {
	t.Helper()
	frame, _ := r.g.frame(r.g.history()-scroll, r.emu.Height())
	if frame.Placements == nil {
		return nil
	}
	var views []placementView
	require.NoError(t, json.Unmarshal(frame.Placements, &views))
	return views
}

func TestGraphicsAnswersSupportQueries(t *testing.T) {
	rig := newRig(80, 24)

	rig.g.feed([]byte(apc("i=31,s=1,v=1,a=q,t=d,f=24", []byte("123"))))
	rig.g.feed([]byte(apc("i=32,s=1,v=1,a=q,t=d,f=24,q=1", []byte("123"))))
	rig.g.feed([]byte(apc("s=1,v=1,a=q,t=d,f=24", []byte("123"))))
	rig.g.feed([]byte(apc("i=33,s=2,v=2,a=q,t=d,f=24", []byte("123"))))

	require.Len(t, rig.replies, 2)
	assert.Equal(t, "\x1b_Gi=31;OK\x1b\\", rig.replies[0])
	assert.Equal(t, "\x1b_Gi=33;EINVAL:data does not match the size\x1b\\", rig.replies[1])
	assert.Empty(t, rig.g.images)
}

func TestGraphicsPlacesTransmittedImagesAtTheCursor(t *testing.T) {
	rig := newRig(80, 24)

	rig.g.feed([]byte("\x1b[3;5H" + apc("a=T,i=7,f=24,s=20,v=40", pixels(20, 40))))

	views := rig.placements(t, 0)
	require.Len(t, views, 1)
	assert.Equal(t, placementView{Image: 1, X: 4, Y: 2, Cols: 2, Rows: 2, W: 2, H: 2, SW: 20, SH: 40}, views[0])
	assert.Equal(t, 6, rig.emu.CursorPosition().X)
	assert.Equal(t, 3, rig.emu.CursorPosition().Y)
	assert.Equal(t, []string{"\x1b_Gi=7;OK\x1b\\"}, rig.replies)

	frame, _ := rig.g.frame(0, 24)
	assert.Empty(t, frame.Images, "an image is delivered once")
	rig.g.resync()
	frame, _ = rig.g.frame(0, 24)
	require.Len(t, frame.Images, 1)
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(frame.Images[0].Src, "data:image/png;base64,"))
	require.NoError(t, err)
	decoded, err := png.Decode(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, image.Rect(0, 0, 20, 40), decoded.Bounds())
}

func TestGraphicsJoinsChunksSplitAcrossReads(t *testing.T) {
	rig := newRig(80, 24)
	data := pixels(10, 20)
	first := apc("a=T,i=9,f=24,s=10,v=20,m=1", data[:300])
	last := apc("m=0", data[300:])
	stream := "before" + first + last + "after"

	for i := 0; i < len(stream); i += 7 {
		rig.g.feed([]byte(stream[i:min(i+7, len(stream))]))
	}

	require.Len(t, rig.placements(t, 0), 1)
	assert.Contains(t, rig.emu.String(), "before")
	assert.Contains(t, rig.emu.String(), "after")
	assert.NotContains(t, rig.emu.String(), "_G")
}

func TestGraphicsKeepsImagesWithTheirText(t *testing.T) {
	rig := newRig(20, 5)
	rig.g.feed([]byte(apc("a=T,i=1,f=24,s=10,v=40,C=1", pixels(10, 40))))
	rig.g.feed([]byte(strings.Repeat("\n", 5)))

	views := rig.placements(t, 0)
	require.Len(t, views, 1)
	assert.Equal(t, -1, views[0].Y, "scrolled up with the text")

	scrolledBack := rig.placements(t, 1)
	require.Len(t, scrolledBack, 1)
	assert.Equal(t, 0, scrolledBack[0].Y)

}

func TestGraphicsDropsImagesWhenTheScreenIsCleared(t *testing.T) {
	rig := newRig(20, 5)
	rig.g.feed([]byte(apc("a=T,i=1,f=24,s=10,v=40,C=1", pixels(10, 40))))
	require.Len(t, rig.placements(t, 0), 1)

	rig.g.feed([]byte("\x1b[2J"))

	assert.Empty(t, rig.placements(t, 0))
}

func TestGraphicsDeletesPlacementsAndFreesImages(t *testing.T) {
	rig := newRig(80, 24)
	rig.g.feed([]byte(apc("a=T,i=1,f=24,s=10,v=20", pixels(10, 20))))
	rig.g.feed([]byte(apc("a=p,i=1,p=2,C=1", nil)))
	require.Len(t, rig.placements(t, 0), 2)

	rig.g.feed([]byte("\x1b_Ga=d,d=i,i=1,p=2\x1b\\"))
	assert.Len(t, rig.placements(t, 0), 1)
	assert.Len(t, rig.g.images, 1, "lowercase keeps the image data")

	rig.g.feed([]byte("\x1b_Ga=d,d=A\x1b\\"))
	assert.Empty(t, rig.placements(t, 0))
	assert.Empty(t, rig.g.images)
	assert.Zero(t, rig.g.stored)
}

func TestGraphicsReplacesAPlacementWithTheSameID(t *testing.T) {
	rig := newRig(80, 24)
	rig.g.feed([]byte(apc("a=T,i=1,p=3,f=24,s=10,v=20,C=1", pixels(10, 20))))
	rig.g.feed([]byte("\x1b[5;5H\x1b_Ga=p,i=1,p=3,C=1\x1b\\"))

	views := rig.placements(t, 0)
	require.Len(t, views, 1)
	assert.Equal(t, 4, views[0].Y)
}

func TestGraphicsEvictsTheOldestImagesOverTheBudget(t *testing.T) {
	rig := newRig(80, 24)
	big := &storedImage{uid: 100, png: make([]byte, maxStoredBytes-10)}
	rig.g.images[big.uid] = big
	rig.g.stored = len(big.png)

	rig.g.feed([]byte(apc("a=t,i=1,f=24,s=100,v=100", pixels(100, 100))))

	assert.NotContains(t, rig.g.images, 100)
	assert.NotNil(t, rig.g.imageByID(1))
	assert.Equal(t, []int{100}, rig.g.dropped)
}

func TestGraphicsAssignsIDsForImageNumbers(t *testing.T) {
	rig := newRig(80, 24)

	rig.g.feed([]byte(apc("a=t,I=13,f=24,s=1,v=1", []byte("123"))))

	require.Len(t, rig.replies, 1)
	assert.Equal(t, fmt.Sprintf("\x1b_Gi=%d,I=13;OK\x1b\\", autoIDBase+1), rig.replies[0])
}

func TestGraphicsIgnoresOtherEscapeStrings(t *testing.T) {
	rig := newRig(80, 24)

	rig.g.feed([]byte("a\x1b_Xnot graphics\x1b\\b\x1b"))
	rig.g.feed([]byte("[1;1Hc"))

	assert.True(t, strings.HasPrefix(strings.TrimSpace(rig.emu.String()), "c"), rig.emu.String())
	assert.Empty(t, rig.replies)
}

func TestGraphicsRejectsNonInlineMediumsAndAcceptsUnpaddedInline(t *testing.T) {
	rig := newRig(80, 24)
	var encoded bytes.Buffer
	require.NoError(t, png.Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 30, 20))))
	path := t.TempDir() + "/tty-graphics-protocol-pic.png"
	require.NoError(t, os.WriteFile(path, encoded.Bytes(), 0o600))
	unpaddedInline := strings.TrimRight(base64.StdEncoding.EncodeToString(encoded.Bytes()), "=")

	rig.g.feed([]byte("\x1b_Ga=T,i=4,f=100,t=d;" + unpaddedInline + "\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=T,i=5,f=100,t=f;" + base64.StdEncoding.EncodeToString([]byte(path)) + "\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=T,i=6,f=100,t=t;" + base64.StdEncoding.EncodeToString([]byte(path)) + "\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=T,i=7,f=100,t=s;" + base64.StdEncoding.EncodeToString([]byte("nonexistent-shm")) + "\x1b\\"))

	views := rig.placements(t, 0)
	require.Len(t, views, 1)
	assert.Equal(t, 3, views[0].Cols)
	assert.Equal(t, []string{
		"\x1b_Gi=4;OK\x1b\\",
		"\x1b_Gi=5;EINVAL:unsupported medium\x1b\\",
		"\x1b_Gi=6;EINVAL:unsupported medium\x1b\\",
		"\x1b_Gi=7;EINVAL:unsupported medium\x1b\\",
	}, rig.replies)
	assert.FileExists(t, path, "rejected file transfer must never remove the target")
}

func TestGraphicsRejectsOverflowingDimensions(t *testing.T) {
	rig := newRig(80, 24)

	rig.g.feed([]byte(apc("a=T,i=1,f=32,s=4294967296,v=4294967296", []byte{})))
	rig.g.feed([]byte(apc("a=T,i=2,f=32,s=3037000500,v=3037000500", []byte{})))
	rig.g.feed([]byte(apc("a=T,i=3,f=32,s=-4,v=-4", []byte{})))

	assert.Empty(t, rig.g.images)
	assert.Equal(t, []string{
		"\x1b_Gi=1;EINVAL:bad image size\x1b\\",
		"\x1b_Gi=2;EINVAL:bad image size\x1b\\",
		"\x1b_Gi=3;EINVAL:bad image size\x1b\\",
	}, rig.replies)
}

func TestGraphicsPrunesClearedPlacementsAndKeepsMainAcrossAltScreen(t *testing.T) {
	rig := newRig(20, 5)
	rig.g.feed([]byte(apc("a=T,i=1,f=24,s=10,v=20,C=1", pixels(10, 20))))
	require.Len(t, rig.placements(t, 0), 1)

	rig.g.feed([]byte("\x1b[?1049h"))
	assert.Empty(t, rig.placements(t, 0))
	assert.Len(t, rig.g.places, 1, "entering alt screen preserves main-screen placements")

	rig.g.feed([]byte(apc("a=T,i=2,f=24,s=10,v=20,C=1", pixels(10, 20))))
	require.Len(t, rig.placements(t, 0), 1)
	assert.Len(t, rig.g.places, 2)

	rig.g.feed([]byte("\x1b[?1049l"))
	views := rig.placements(t, 0)
	require.Len(t, views, 1)
	assert.Equal(t, 1, views[0].Image)
	assert.Len(t, rig.g.places, 1, "leaving alt screen prunes alt-screen placements")
	assert.Nil(t, rig.g.imageByID(2), "unreferenced alt-screen image is freed")

	rig.g.feed([]byte("\x1b[2J"))
	frame, _ := rig.g.frame(rig.g.history(), rig.emu.Height())
	assert.Empty(t, rig.g.places)
	assert.Empty(t, rig.g.images)
	assert.Zero(t, rig.g.stored)
	assert.Equal(t, []int{1}, frame.Dropped)
	assert.False(t, rig.g.active())
}

func TestGraphicsSizesPlacementsFromCellCounts(t *testing.T) {
	rig := newRig(80, 24)

	rig.g.feed([]byte(apc("a=T,i=1,f=24,s=100,v=50,c=4,C=1", pixels(100, 50))))
	rig.g.feed([]byte("\x1b[3;1H" + apc("a=T,i=2,f=24,s=100,v=50,r=6,C=1", pixels(100, 50))))

	views := rig.placements(t, 0)
	require.Len(t, views, 2)
	assert.Equal(t, placementView{Image: 1, Cols: 4, Rows: 1, W: 4, H: 1, SW: 100, SH: 50}, views[0])
	assert.Equal(t, 6, views[1].Rows)
	assert.InDelta(t, 24, views[1].W, 0.01)
}

func TestGraphicsDeleteAndFreeDropsUnplacedImages(t *testing.T) {
	rig := newRig(20, 5)
	rig.g.feed([]byte(apc("a=t,i=1,f=24,s=2,v=2", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,I=7,f=24,s=2,v=2", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,I=7,f=24,s=2,v=2", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,i=10,f=24,s=2,v=2", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,i=12,f=24,s=2,v=2", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,i=13,f=24,s=2,v=2", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,f=24,s=2,v=2", pixels(2, 2))))
	require.Len(t, rig.g.images, 7)

	rig.g.feed([]byte("\x1b_Ga=d,d=I,i=1,p=9\x1b\\"))
	assert.NotNil(t, rig.g.imageByID(1), "non-zero placement id does not free unplaced image")

	rig.g.feed([]byte("\x1b_Ga=d,d=I,i=1\x1b\\"))
	assert.Nil(t, rig.g.imageByID(1))

	rig.g.feed([]byte("\x1b_Ga=d,d=I,i=0\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=d,d=N,I=0\x1b\\"))
	assert.Len(t, rig.g.images, 6, "zero id and number do not delete anonymous images")

	rig.g.feed([]byte("\x1b_Ga=d,d=N,I=7\x1b\\"))
	assert.Nil(t, rig.g.imageByNumber(7))
	assert.Len(t, rig.g.images, 4)

	rig.g.feed([]byte("\x1b_Ga=d,d=R,x=0,y=12\x1b\\"))
	assert.Nil(t, rig.g.imageByID(10))
	assert.Nil(t, rig.g.imageByID(12))
	assert.NotNil(t, rig.g.imageByID(13))
	assert.Len(t, rig.g.images, 2, "range delete excludes anonymous zero-id images")

	wantStored := 0
	for _, img := range rig.g.images {
		wantStored += len(img.png)
	}
	assert.Equal(t, wantStored, rig.g.stored)
}

func TestGraphicsIgnoresZeroAndNegativeIDsOnPutAndPlacedDelete(t *testing.T) {
	rig := newRig(20, 5)
	rig.g.feed([]byte(apc("a=T,i=5,f=24,s=2,v=2,C=1", pixels(2, 2))))
	rig.g.feed([]byte("\x1b[2;1H" + apc("a=T,f=24,s=2,v=2,C=1", pixels(2, 2))))
	rig.g.feed([]byte(apc("a=t,i=-1,f=24,s=2,v=2", pixels(2, 2))))
	require.Len(t, rig.g.places, 2)
	assert.Nil(t, rig.g.imageByID(0))
	assert.Nil(t, rig.g.imageByID(-1))
	assert.Nil(t, rig.g.imageByNumber(0))

	rig.g.feed([]byte("\x1b_Ga=p\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=p,I=0\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=p,i=-1\x1b\\"))
	assert.Len(t, rig.g.places, 2, "put without positive id or number places nothing")

	rig.g.feed([]byte("\x1b_Ga=d,d=n\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=d,d=N,I=0\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=d,d=i\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=d,d=I,i=0\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=d,d=I,i=5,p=-1\x1b\\"))
	rig.g.feed([]byte("\x1b_Ga=d,d=R,x=0,y=4\x1b\\"))
	assert.Len(t, rig.g.places, 2, "zero/negative selectors and range starting at 0 keep placed images")
	assert.NotNil(t, rig.g.imageByID(5))
	assert.Len(t, rig.g.images, 3)
	assert.Equal(t, []string{"\x1b_Gi=5;OK\x1b\\"}, rig.replies, "negative/zero ids emit no malformed headerless replies")

	// Negative placement id clamps to 0 and overflowing source rect clamps to remaining image bounds.
	rig.g.feed([]byte(apc("a=T,i=6,p=-3,f=24,s=10,v=20,x=2,y=4,w=9223372036854775807,h=9223372036854775807,C=1", pixels(10, 20))))
	views := rig.placements(t, 0)
	var placed *placementView
	for i := range views {
		if views[i].Image == rig.g.imageByID(6).uid {
			placed = &views[i]
		}
	}
	require.NotNil(t, placed)
	assert.Equal(t, 8, placed.SW)
	assert.Equal(t, 16, placed.SH)
	for _, p := range rig.g.places {
		assert.GreaterOrEqual(t, p.pid, 0)
	}

	// Partially scrolled-off placement is not matched by omitted/zero/negative 1-based row/cell selectors.
	scrolled := newRig(20, 4)
	scrolled.g.feed([]byte(apc("a=T,i=9,f=24,s=10,v=60,r=3", pixels(10, 60)) + "\r\n\r\n"))
	require.Len(t, scrolled.g.places, 1)
	require.Greater(t, scrolled.g.history(), 0)
	scrolled.g.feed([]byte("\x1b_Ga=d,d=y\x1b\\"))
	scrolled.g.feed([]byte("\x1b_Ga=d,d=y,y=0\x1b\\"))
	scrolled.g.feed([]byte("\x1b_Ga=d,d=y,y=-1\x1b\\"))
	scrolled.g.feed([]byte("\x1b_Ga=d,d=p,x=1,y=0\x1b\\"))
	scrolled.g.feed([]byte("\x1b_Ga=d,d=q,x=1,y=0,z=0\x1b\\"))
	scrolled.g.feed([]byte("\x1b_Ga=d,d=x,x=0\x1b\\"))
	assert.Len(t, scrolled.g.places, 1)
}
