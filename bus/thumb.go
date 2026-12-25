package bus

// Thumbnails exist for one reason: the message list must never make a phone
// download and decode originals. 168 camera photos in the default channel meant
// ~450 MB of transfer and ~5 GB of decoded pixels just to open the page, which a
// 3 GB iPhone pays for with a freeze every couple of centimetres of scrolling.
//
// The design mirrors the 10 KB text cut-off in store.go: the list shows a small
// version, the original stays one tap away. Thumbnails are derived data — they
// live outside files/, never count against the quota, and can be deleted at any
// time (they are rebuilt on demand and by the hourly sweep).

import (
	"bufio"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	// Twice the largest size the UI ever draws, so it stays sharp on Retina.
	thumbMaxW = 800
	thumbMaxH = 480

	// Upper bound on the memory one decode may take. The production box has
	// under 500 MB of RAM and is shared, so a huge image gets no preview rather
	// than a chance to push the machine into swap.
	thumbMaxDecodeBytes = 80 << 20

	// Formats the standard library cannot decode (WebP) are sent as they are,
	// but only while they are about as small as a thumbnail would be.
	thumbPassThroughBytes = 1 << 20
)

var (
	// thumbsDir is a variable (not const) so tests can point it at a temp dir.
	thumbsDir = "./thumbs"

	// One decode at a time, for the same reason as thumbMaxDecodeBytes.
	thumbMu sync.Mutex

	imageNameRe = regexp.MustCompile(`(?i)\.(jpe?g|png|gif|webp|bmp)$`)

	errNoThumb = errors.New("image cannot be thumbnailed")
)

// thumbPath maps a message ID to its thumbnail, which survives pin and unpin.
func thumbPath(id string) string {
	return filepath.Join(thumbsDir, filepath.FromSlash(unpinnedID(id)))
}

func removeThumb(id string) { os.Remove(thumbPath(id)) }

// warmThumb prepares the thumbnail of a message that just arrived, so the first
// phone to look at it does not have to wait for the decode.
func warmThumb(id string) {
	if imageNameRe.MatchString(id) {
		go ensureThumb(id)
	}
}

// handleThumb serves GET /api/thumb/{id}: a small JPEG of an image message.
// 415 means "no preview for this one"; the UI then shows the file card alone.
func handleThumb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/thumb/")
	if !imageNameRe.MatchString(id) {
		http.Error(w, "Not an image", http.StatusBadRequest)
		return
	}
	src, err := locateFile(id)
	if errors.Is(err, os.ErrNotExist) {
		http.Error(w, "File not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// IDs never point at different content later, so the browser may keep the
	// result forever. "private": this is the user's data, not for shared caches.
	const keep = "private, max-age=31536000, immutable"

	if ensureThumb(id) == nil {
		w.Header().Set("Cache-Control", keep)
		w.Header().Set("Content-Type", "image/jpeg") // safe: we encoded it ourselves
		http.ServeFile(w, r, thumbPath(id))
		return
	}
	if st, err := os.Stat(src); err == nil && st.Size() <= thumbPassThroughBytes {
		// Untrusted bytes: same non-renderable headers as handleDownload.
		w.Header().Set("Cache-Control", keep)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		http.ServeFile(w, r, src)
		return
	}
	http.Error(w, "No preview for this image", http.StatusUnsupportedMediaType)
}

// ensureThumb makes the thumbnail for id unless it already exists.
func ensureThumb(id string) (err error) {
	dst := thumbPath(id)
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	src, err := locateFile(id)
	if err != nil {
		return err
	}

	thumbMu.Lock()
	defer thumbMu.Unlock()
	if _, err := os.Stat(dst); err == nil {
		return nil // made while we were waiting for the lock
	}

	// Images are untrusted input, and most of the time this runs in the
	// background, where a panicking decoder would end the whole process — again
	// after every restart, because the startup sweep would hit the same file.
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[SYSTEM] THUMB %s: decoder panic: %v", id, r)
			err = errNoThumb
		}
	}()

	img, err := decodeSmall(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	// Write-then-rename: a reader can never see half a thumbnail.
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = jpeg.Encode(tmp, img, &jpeg.Options{Quality: 78})
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return err
	}
	debug.FreeOSMemory() // hand the decode buffers back now, not at the next GC
	return nil
}

// decodeSmall decodes src and returns it upright and shrunk to thumbnail size.
func decodeSmall(src string) (image.Image, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	cfg, format, err := image.DecodeConfig(bufio.NewReader(f))
	if err != nil {
		return nil, errNoThumb
	}
	orientation, bytesPerPixel := 1, 4.0 // PNG and GIF decode to RGBA at most
	switch {
	case format == "jpeg":
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		orientation, bytesPerPixel = scanJPEG(bufio.NewReader(f))
	case cfg.ColorModel == color.RGBA64Model || cfg.ColorModel == color.NRGBA64Model:
		bytesPerPixel = 8
	}
	if cfg.Width <= 0 || cfg.Height <= 0 ||
		float64(cfg.Width)*float64(cfg.Height)*bytesPerPixel > thumbMaxDecodeBytes {
		return nil, errNoThumb
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bufio.NewReader(f))
	if err != nil {
		return nil, errNoThumb
	}

	// Orientations 5-8 swap the axes, so fit the box the picture ends up in.
	maxW, maxH := thumbMaxW, thumbMaxH
	if orientation >= 5 {
		maxW, maxH = maxH, maxW
	}
	return upright(shrink(img, maxW, maxH), orientation), nil
}

// shrink averages every source pixel into a copy that fits maxW x maxH. It reads
// the source one row at a time, so the extra memory is a single row.
func shrink(src image.Image, maxW, maxH int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := sw, sh
	if dw > maxW {
		dw, dh = maxW, sh*maxW/sw
	}
	if dh > maxH {
		dw, dh = sw*maxH/sh, maxH
	}
	dw, dh = max(dw, 1), max(dh, 1)

	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	row := image.NewRGBA(image.Rect(0, 0, sw, 1))
	sum := make([]uint64, dw*3)
	column := make([]int, sw) // source x -> destination x
	perColumn := make([]uint64, dw)
	for x := range column {
		column[x] = x * dw / sw
		perColumn[column[x]]++
	}

	rows := uint64(0)
	for y := 0; y < sh; y++ {
		// White first, then Over: transparent PNGs get a white background, and
		// image/draw has fast paths for every type the decoders return.
		draw.Draw(row, row.Rect, image.White, image.Point{}, draw.Src)
		draw.Draw(row, row.Rect, src, image.Pt(b.Min.X, b.Min.Y+y), draw.Over)
		for x, dx := range column {
			p := row.Pix[x*4 : x*4+3 : x*4+3]
			s := sum[dx*3 : dx*3+3 : dx*3+3]
			s[0] += uint64(p[0])
			s[1] += uint64(p[1])
			s[2] += uint64(p[2])
		}
		rows++
		dy := y * dh / sh
		if y+1 < sh && (y+1)*dh/sh == dy {
			continue
		}
		out := dst.Pix[dy*dst.Stride:]
		for dx := 0; dx < dw; dx++ {
			n := perColumn[dx] * rows
			out[dx*4] = uint8(sum[dx*3] / n)
			out[dx*4+1] = uint8(sum[dx*3+1] / n)
			out[dx*4+2] = uint8(sum[dx*3+2] / n)
			out[dx*4+3] = 255
		}
		clear(sum)
		rows = 0
	}
	return dst
}

// upright applies an EXIF orientation (1-8). Phones store portrait photos
// sideways plus this flag, and re-encoding drops the flag.
func upright(src *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return src
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if orientation >= 5 {
		dst = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dx, dy := x, y
			switch orientation {
			case 2:
				dx = w - 1 - x
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dy = h - 1 - y
			case 5:
				dx, dy = y, x
			case 6:
				dx, dy = h-1-y, x
			case 7:
				dx, dy = h-1-y, w-1-x
			case 8:
				dx, dy = y, w-1-x
			}
			dst.SetRGBA(dx, dy, src.RGBAAt(x, y))
		}
	}
	return dst
}

// scanJPEG walks the JPEG header up to the frame marker and reports the EXIF
// orientation (1 when absent) and what image/jpeg will allocate per pixel.
func scanJPEG(r *bufio.Reader) (orientation int, bytesPerPixel float64) {
	orientation, bytesPerPixel = 1, 3 // 3 = no chroma subsampling, the worst baseline case
	var head [4]byte
	if _, err := io.ReadFull(r, head[:2]); err != nil || head[0] != 0xFF || head[1] != 0xD8 {
		return
	}
	for {
		if _, err := io.ReadFull(r, head[:]); err != nil || head[0] != 0xFF {
			return
		}
		marker, size := head[1], int(binary.BigEndian.Uint16(head[2:]))-2
		if size < 0 {
			return
		}
		switch marker {
		case 0xC0, 0xC1, 0xC2: // frame header: the last thing we need
			seg := make([]byte, size)
			if _, err := io.ReadFull(r, seg); err != nil || size < 6 || size < 6+3*int(seg[5]) {
				return
			}
			samples, most := 0, 1
			for i := 0; i < int(seg[5]); i++ {
				hv := int(seg[6+3*i+1])
				n := (hv >> 4) * (hv & 15)
				samples, most = samples+n, max(most, n)
			}
			bytesPerPixel = float64(samples) / float64(most)
			if marker == 0xC2 {
				// Progressive: every coefficient is kept as an int32 until the
				// last scan, on top of the finished image.
				bytesPerPixel *= 5
			}
			return
		case 0xDA:
			return
		case 0xE1: // APP1: EXIF lives here
			seg := make([]byte, size)
			if _, err := io.ReadFull(r, seg); err != nil {
				return
			}
			if o := exifOrientation(seg); o != 0 {
				orientation = o
			}
		default:
			if _, err := r.Discard(size); err != nil {
				return
			}
		}
	}
}

// exifOrientation returns tag 0x0112 of an APP1 segment, or 0 if there is none.
func exifOrientation(seg []byte) int {
	if len(seg) < 14 || string(seg[:6]) != "Exif\x00\x00" {
		return 0
	}
	tiff := seg[6:]
	var bo binary.ByteOrder = binary.BigEndian
	if string(tiff[:2]) == "II" {
		bo = binary.LittleEndian
	}
	at := int64(bo.Uint32(tiff[4:]))
	if at+2 > int64(len(tiff)) {
		return 0
	}
	n := int64(bo.Uint16(tiff[at:]))
	for i := int64(0); i < n; i++ {
		e := at + 2 + i*12
		if e+12 > int64(len(tiff)) {
			return 0
		}
		if bo.Uint16(tiff[e:]) == 0x0112 {
			if o := int(bo.Uint16(tiff[e+8:])); o >= 1 && o <= 8 {
				return o
			}
			return 0
		}
	}
	return 0
}

// sweepThumbs makes the thumbnail set match the store: every image has one,
// and nothing outlives the message it was made from. Runs at startup and hourly.
func sweepThumbs() {
	wanted := map[string]bool{}
	made := 0
	filepath.Walk(filesDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if info.Name() == ".chunks" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(filesDir, path)
		if err != nil || !imageNameRe.MatchString(rel) {
			return nil
		}
		id := filepath.ToSlash(rel)
		wanted[thumbPath(id)] = true
		if _, err := os.Stat(thumbPath(id)); err != nil {
			if ensureThumb(id) == nil {
				made++
			}
			time.Sleep(thumbSweepPause)
		}
		return nil
	})

	removed := 0
	filepath.Walk(thumbsDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || wanted[path] {
			return nil
		}
		// A message that arrived after the first walk is not in wanted yet;
		// leave anything fresh for the next sweep to judge.
		if time.Since(info.ModTime()) > time.Hour && os.Remove(path) == nil {
			removed++
		}
		return nil
	})
	if made+removed > 0 {
		log.Printf("[SYSTEM] THUMBS: made %d, removed %d orphans", made, removed)
	}
}

// thumbSweepPause keeps the first sweep over an old store from hogging the CPU.
var thumbSweepPause = 150 * time.Millisecond
