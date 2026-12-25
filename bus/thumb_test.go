package bus

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func thumbStore(t *testing.T) {
	t.Helper()
	oldFiles, oldThumbs, oldPause := filesDir, thumbsDir, thumbSweepPause
	filesDir, thumbsDir, thumbSweepPause = t.TempDir(), t.TempDir(), 0
	t.Cleanup(func() { filesDir, thumbsDir, thumbSweepPause = oldFiles, oldThumbs, oldPause })
}

func put(t *testing.T, name string, data []byte) {
	t.Helper()
	path := filepath.Join(filesDir, name)
	os.MkdirAll(filepath.Dir(path), 0755)
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
}

// halves paints the left half red and the right half blue.
func halves(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{220, 20, 20, 255}
			if x >= w/2 {
				c = color.RGBA{20, 20, 220, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func asJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 92}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func asPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// withOrientation inserts an EXIF APP1 segment right after the JPEG SOI marker.
func withOrientation(jpg []byte, o uint16) []byte {
	tiff := []byte("II*\x00\x08\x00\x00\x00\x01\x00")
	tiff = binary.LittleEndian.AppendUint16(tiff, 0x0112)
	tiff = binary.LittleEndian.AppendUint16(tiff, 3)
	tiff = binary.LittleEndian.AppendUint32(tiff, 1)
	tiff = binary.LittleEndian.AppendUint16(tiff, o)
	tiff = append(tiff, 0, 0, 0, 0, 0, 0)
	seg := append([]byte("Exif\x00\x00"), tiff...)
	out := append([]byte{0xFF, 0xD8, 0xFF, 0xE1}, binary.BigEndian.AppendUint16(nil, uint16(len(seg)+2))...)
	return append(append(out, seg...), jpg[2:]...)
}

func getThumb(t *testing.T, id string) (*httptest.ResponseRecorder, image.Image) {
	t.Helper()
	w := httptest.NewRecorder()
	handleThumb(w, httptest.NewRequest("GET", "/api/thumb/"+id, nil))
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/jpeg" {
		return w, nil
	}
	img, err := jpeg.Decode(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("%s: response is not a JPEG: %v", id, err)
	}
	return w, img
}

func isRed(c color.Color) bool  { r, _, b, _ := c.RGBA(); return r > 2*b }
func isBlue(c color.Color) bool { r, _, b, _ := c.RGBA(); return b > 2*r }

func TestThumbFitsTheBoxAndKeepsTheAspect(t *testing.T) {
	thumbStore(t)
	for _, c := range []struct{ w, h, wantW, wantH int }{
		{1600, 1200, 640, 480}, // photo
		{600, 1300, 221, 480},  // phone screenshot
		{3000, 300, 800, 80},   // banner
		{100, 60, 100, 60},     // already small: never enlarged
	} {
		put(t, "1700000000_pc_a.jpg", asJPEG(t, halves(c.w, c.h)))
		os.RemoveAll(thumbsDir)
		w, img := getThumb(t, "1700000000_pc_a.jpg")
		if img == nil {
			t.Fatalf("%dx%d: no thumbnail, status %d", c.w, c.h, w.Code)
		}
		b := img.Bounds()
		if b.Dx() != c.wantW || b.Dy() != c.wantH {
			t.Errorf("%dx%d: want %dx%d, got %dx%d", c.w, c.h, c.wantW, c.wantH, b.Dx(), b.Dy())
		}
		if !isRed(img.At(b.Dx()/4, b.Dy()/2)) || !isBlue(img.At(b.Dx()*3/4, b.Dy()/2)) {
			t.Errorf("%dx%d: colours moved", c.w, c.h)
		}
		if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
			t.Errorf("thumbnail must be cacheable, got %q", w.Header().Get("Cache-Control"))
		}
	}
}

// Phones store portrait photos sideways plus an EXIF flag. The re-encoded
// thumbnail has no flag, so the pixels themselves must be turned.
func TestThumbHonoursEXIFOrientation(t *testing.T) {
	thumbStore(t)
	raw := asJPEG(t, halves(1200, 900)) // red on the left as stored
	at := func(img image.Image, fx, fy float64) color.Color {
		b := img.Bounds()
		return img.At(int(fx*float64(b.Dx())), int(fy*float64(b.Dy())))
	}
	for o, redAt := range map[uint16][2]float64{
		1: {.2, .5}, 2: {.8, .5}, 3: {.8, .5}, 4: {.2, .5},
		5: {.5, .2}, 6: {.5, .2}, 7: {.5, .8}, 8: {.5, .8},
	} {
		put(t, "1700000000_mobile_o.jpg", withOrientation(raw, o))
		os.RemoveAll(thumbsDir)
		_, img := getThumb(t, "1700000000_mobile_o.jpg")
		if img == nil {
			t.Fatalf("orientation %d: no thumbnail", o)
		}
		if portrait := img.Bounds().Dy() > img.Bounds().Dx(); portrait != (o >= 5) {
			t.Errorf("orientation %d: portrait=%v, bounds %v", o, portrait, img.Bounds())
		}
		if !isRed(at(img, redAt[0], redAt[1])) || !isBlue(at(img, 1-redAt[0], 1-redAt[1])) {
			t.Errorf("orientation %d: red half is not where it should be", o)
		}
	}
}

func TestThumbTransparencyBecomesWhite(t *testing.T) {
	thumbStore(t)
	put(t, "1700000000_pc_t.png", asPNG(t, image.NewNRGBA(image.Rect(0, 0, 50, 50))))
	_, img := getThumb(t, "1700000000_pc_t.png")
	if img == nil {
		t.Fatal("no thumbnail")
	}
	if r, g, b, _ := img.At(25, 25).RGBA(); r>>8 < 250 || g>>8 < 250 || b>>8 < 250 {
		t.Errorf("transparent pixels must come out white, got %d %d %d", r>>8, g>>8, b>>8)
	}
}

// The server has very little RAM: a picture that would need more than the
// budget must be refused from its header alone, never decoded.
func TestThumbRefusesWhatItCannotAfford(t *testing.T) {
	thumbStore(t)
	huge := asPNG(t, image.NewGray(image.Rect(0, 0, 8, 8)))
	binary.BigEndian.PutUint32(huge[16:], 60000) // claim 60000x60000 in IHDR
	binary.BigEndian.PutUint32(huge[20:], 60000)
	put(t, "1700000000_pc_bomb.png", append(huge, make([]byte, thumbPassThroughBytes)...))
	if w, _ := getThumb(t, "1700000000_pc_bomb.png"); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("want 415, got %d", w.Code)
	} else if strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Error("a refusal must not be cached forever")
	}
}

// A small file the standard library cannot decode is passed through, but it is
// untrusted: it must not come back in any form a browser would render as a page.
func TestThumbPassThroughIsNeverRenderable(t *testing.T) {
	thumbStore(t)
	put(t, "1700000000_pc_x.webp", []byte("<script>alert(1)</script>"))
	w, _ := getThumb(t, "1700000000_pc_x.webp")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("unsafe pass-through: %d %v", w.Code, w.Header())
	}
	put(t, "1700000000_pc_page.html", []byte("<script>alert(1)</script>"))
	if w, _ := getThumb(t, "1700000000_pc_page.html"); w.Code != http.StatusBadRequest {
		t.Errorf("non-images must be refused, got %d", w.Code)
	}
	if w, _ := getThumb(t, "../config.json/../x.png"); w.Code != http.StatusBadRequest {
		t.Errorf("path traversal must be refused, got %d", w.Code)
	}
}

// Pinning renames the original; the thumbnail must survive that, and deleting
// the message must delete the thumbnail with it.
func TestThumbFollowsItsMessage(t *testing.T) {
	thumbStore(t)
	id, pinned := "work/1700000000_pc_a.jpg", "work/pinned_1700000000_pc_a.jpg"
	put(t, id, asJPEG(t, halves(40, 40)))
	getThumb(t, id)
	if thumbPath(id) != thumbPath(pinned) {
		t.Fatalf("pin must not change the thumbnail path: %s vs %s", thumbPath(id), thumbPath(pinned))
	}
	act := func(id, action string) {
		w := httptest.NewRecorder()
		handleAction(w, httptest.NewRequest("POST", "/api/action", strings.NewReader(`{"id":"`+id+`","action":"`+action+`"}`)))
		if w.Code != 200 {
			t.Fatalf("%s %s: %d", action, id, w.Code)
		}
	}
	act(id, "pin")
	if _, err := os.Stat(thumbPath(pinned)); err != nil {
		t.Error("thumbnail lost on pin")
	}
	if w, img := getThumb(t, id); img == nil {
		t.Errorf("the address from before the pin must still work, got %d", w.Code)
	}
	act(pinned, "delete")
	if _, err := os.Stat(thumbPath(pinned)); !os.IsNotExist(err) {
		t.Error("deleting the message left a copy of the picture behind")
	}
}

func TestSweepMakesMissingThumbs(t *testing.T) {
	thumbStore(t)
	put(t, "1700000000_pc_a.jpg", asJPEG(t, halves(40, 40)))
	put(t, "work/pinned_1700000001_pc_b.png", asPNG(t, halves(40, 40)))
	put(t, "1700000002_pc_text.txt", []byte("hi"))
	sweepThumbs()
	for _, id := range []string{"1700000000_pc_a.jpg", "work/1700000001_pc_b.png"} {
		if _, err := os.Stat(thumbPath(id)); err != nil {
			t.Errorf("sweep did not make %s", id)
		}
	}
}

// A decoder bug must cost one preview, not the process: in the background there
// is no HTTP handler to catch the panic, and the startup sweep would hit the
// same file after every restart.
func TestThumbDecoderPanicIsContained(t *testing.T) {
	thumbStore(t)
	image.RegisterFormat("boom", "BOOM",
		func(io.Reader) (image.Image, error) { panic("decoder bug") },
		func(io.Reader) (image.Config, error) {
			return image.Config{ColorModel: color.RGBAModel, Width: 9, Height: 9}, nil
		})
	put(t, "1700000000_pc_bad.png", append([]byte("BOOM"), make([]byte, 2<<20)...))
	put(t, "1700000001_pc_good.png", asPNG(t, halves(40, 30)))

	sweepThumbs()
	if w, _ := getThumb(t, "1700000000_pc_bad.png"); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("want 415, got %d", w.Code)
	}
	if _, img := getThumb(t, "1700000001_pc_good.png"); img == nil {
		t.Error("one bad image must not stop the others")
	}
}
