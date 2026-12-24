package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/image/webp"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
	"github.com/theesfeld/tersewire/internal/storage"
)

const defaultTestDBURL = "postgres://tersewire:tersewire@localhost:5432/tersewire?sslmode=disable"

func testDatabaseURL() string {
	if v := strings.TrimSpace(os.Getenv("DATABASE_URL")); v != "" {
		return v
	}
	return defaultTestDBURL
}

func setupMediaTest(t *testing.T) (*Service, *pgxpool.Pool, *snowflake.Generator, int64) {
	t.Helper()
	ctx := context.Background()

	pool, err := storage.NewPostgresPool(ctx, testDatabaseURL())
	if err != nil {
		t.Fatalf("connect postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := storage.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("run migrations: %v", err)
	}

	sf, err := snowflake.New(1, 2)
	if err != nil {
		t.Fatalf("new snowflake: %v", err)
	}

	mediaDir := filepath.Join(t.TempDir(), "media")
	svc, err := New(pool, sf, mediaDir)
	if err != nil {
		t.Fatalf("new media service: %v", err)
	}

	ownerID := insertTestUser(t, ctx, pool, sf)
	return svc, pool, sf, ownerID
}

func insertTestUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, sf *snowflake.Generator) int64 {
	t.Helper()
	id := sf.MustNextID()
	handle := fmt.Sprintf("mtest_%d", id%100000000)
	_, err := pool.Exec(ctx, `
		INSERT INTO users (id, handle, handle_lower, email, password_hash, display_name)
		VALUES ($1, $2, $3, $4, 'not-a-real-hash', 'Media Test User')
	`, id, handle, strings.ToLower(handle), handle+"@test.local")
	if err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func makeSampleRGBA(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 4) % 256),
				G: uint8((y * 5) % 256),
				B: 180,
				A: 255,
			})
		}
	}
	return img
}

func makeJPEGWithExif(t *testing.T, w, h int, secret string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, makeSampleRGBA(w, h), &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	raw := buf.Bytes()
	if len(raw) < 2 || raw[0] != 0xFF || raw[1] != 0xD8 {
		t.Fatalf("unexpected jpeg SOI header")
	}

	// Build a valid APP1 EXIF segment immediately after SOI.
	exifPayload := append([]byte("Exif\x00\x00"), []byte(secret)...)
	segLen := len(exifPayload) + 2
	var out bytes.Buffer
	out.Write(raw[:2]) // SOI
	out.Write([]byte{0xFF, 0xE1, byte(segLen >> 8), byte(segLen & 0xFF)})
	out.Write(exifPayload)
	out.Write(raw[2:])
	return out.Bytes()
}

func makePNGWithTextChunk(t *testing.T, w, h int, secret string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, makeSampleRGBA(w, h)); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	raw := buf.Bytes()
	// Insert a valid tEXt chunk right before the 12-byte IEND chunk at the end.
	if len(raw) < 12 {
		t.Fatalf("png too short")
	}
	chunkType := []byte("tEXt")
	chunkData := append([]byte("Comment\x00"), []byte(secret)...)
	var crcBuf bytes.Buffer
	crcBuf.Write(chunkType)
	crcBuf.Write(chunkData)
	sum := crc32.ChecksumIEEE(crcBuf.Bytes())

	var out bytes.Buffer
	out.Write(raw[:len(raw)-12])
	_ = binary.Write(&out, binary.BigEndian, uint32(len(chunkData)))
	out.Write(chunkType)
	out.Write(chunkData)
	_ = binary.Write(&out, binary.BigEndian, sum)
	out.Write(raw[len(raw)-12:])
	return out.Bytes()
}

func makeAnimatedGIF(t *testing.T, w, h int) []byte {
	t.Helper()
	pal := color.Palette{
		color.RGBA{0, 0, 0, 255},
		color.RGBA{255, 255, 255, 255},
		color.RGBA{29, 155, 240, 255},
	}
	f1 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	f2 := image.NewPaletted(image.Rect(0, 0, w, h), pal)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f1.SetColorIndex(x, y, 1)
			f2.SetColorIndex(x, y, 2)
		}
	}
	anim := &gif.GIF{
		Image:     []*image.Paletted{f1, f2},
		Delay:     []int{10, 20},
		LoopCount: 0,
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, anim); err != nil {
		t.Fatalf("encode animated gif: %v", err)
	}
	return buf.Bytes()
}

// makeMinimalWebP returns a valid 1x1 VP8 WebP image.
func makeMinimalWebP(t *testing.T) []byte {
	t.Helper()
	const b64 = "UklGRiQAAABXRUJQVlA4IBgAAAAwAQCdASoBAAEAAwA0JaQAA3AA/vuUAAA="
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode webp fixture: %v", err)
	}
	return raw
}

func TestUploadJPEGStripsExif(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	const secret = "GPS_LAT_41.8781_LON_-87.6298_EXIF_MARKER"
	raw := makeJPEGWithExif(t, 64, 48, secret)
	if !bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("fixture did not contain EXIF marker")
	}

	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(raw), "Downtown skyline")
	if err != nil {
		t.Fatalf("Upload JPEG failed: %v", err)
	}

	if m.ID <= 0 {
		t.Fatalf("expected positive snowflake id, got %d", m.ID)
	}
	wantURL := fmt.Sprintf("/media/%d.jpg", m.ID)
	if m.URL != wantURL {
		t.Fatalf("URL = %q, want %q", m.URL, wantURL)
	}
	if m.MimeType != "image/jpeg" {
		t.Fatalf("MimeType = %q, want image/jpeg", m.MimeType)
	}
	if m.Width != 64 || m.Height != 48 {
		t.Fatalf("dimensions = %dx%d, want 64x48", m.Width, m.Height)
	}
	if m.AltText != "Downtown skyline" {
		t.Fatalf("AltText = %q, want Downtown skyline", m.AltText)
	}

	stored, err := os.ReadFile(filepath.Join(svc.MediaDir(), fmt.Sprintf("%d.jpg", m.ID)))
	if err != nil {
		t.Fatalf("read stored jpeg: %v", err)
	}
	if bytes.Contains(stored, []byte(secret)) || bytes.Contains(stored, []byte("Exif\x00\x00")) {
		t.Fatalf("EXIF metadata was not stripped from stored JPEG")
	}
	decoded, err := jpeg.Decode(bytes.NewReader(stored))
	if err != nil {
		t.Fatalf("stored jpeg failed to decode: %v", err)
	}
	if decoded.Bounds().Dx() != 64 || decoded.Bounds().Dy() != 48 {
		t.Fatalf("decoded bounds = %v, want 64x48", decoded.Bounds())
	}

	got, err := svc.GetByID(ctx, m.ID)
	if err != nil {
		t.Fatalf("GetByID failed: %v", err)
	}
	if *got != *m {
		t.Fatalf("GetByID = %+v, want %+v", got, m)
	}
}

func TestUploadPNGStripsMetadataAndSaveGeneratedPNG(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	const secret = "SECRET_PNG_TEXT_METADATA_CHUNK"
	raw := makePNGWithTextChunk(t, 40, 30, secret)
	if !bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("fixture missing tEXt chunk")
	}

	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(raw), "Chart")
	if err != nil {
		t.Fatalf("Upload PNG failed: %v", err)
	}
	if m.MimeType != "image/png" || !strings.HasSuffix(m.URL, ".png") {
		t.Fatalf("unexpected PNG result: %+v", m)
	}

	stored, err := os.ReadFile(filepath.Join(svc.MediaDir(), fmt.Sprintf("%d.png", m.ID)))
	if err != nil {
		t.Fatalf("read stored png: %v", err)
	}
	if bytes.Contains(stored, []byte(secret)) {
		t.Fatalf("PNG ancillary tEXt chunk was not stripped")
	}

	gen, err := svc.SaveGeneratedPNG(ctx, ownerID, raw, "Generated avatar")
	if err != nil {
		t.Fatalf("SaveGeneratedPNG failed: %v", err)
	}
	if gen.MimeType != "image/png" || gen.Width != 40 || gen.Height != 30 {
		t.Fatalf("unexpected generated PNG media: %+v", gen)
	}

	// Reject non-PNG bytes in SaveGeneratedPNG
	jpgBytes := makeJPEGWithExif(t, 16, 16, "x")
	if _, err := svc.SaveGeneratedPNG(ctx, ownerID, jpgBytes, "not png"); err == nil {
		t.Fatalf("expected SaveGeneratedPNG to reject JPEG bytes")
	}
}

func TestUploadAnimatedGIFPreservesFrames(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	raw := makeAnimatedGIF(t, 24, 24)
	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(raw), "Animated wave")
	if err != nil {
		t.Fatalf("Upload GIF failed: %v", err)
	}
	if m.MimeType != "image/gif" || !strings.HasSuffix(m.URL, ".gif") {
		t.Fatalf("unexpected GIF media: %+v", m)
	}
	if m.Width != 24 || m.Height != 24 {
		t.Fatalf("GIF dimensions = %dx%d, want 24x24", m.Width, m.Height)
	}

	stored, err := os.ReadFile(filepath.Join(svc.MediaDir(), fmt.Sprintf("%d.gif", m.ID)))
	if err != nil {
		t.Fatalf("read stored gif: %v", err)
	}
	anim, err := gif.DecodeAll(bytes.NewReader(stored))
	if err != nil {
		t.Fatalf("decode stored gif: %v", err)
	}
	if len(anim.Image) != 2 {
		t.Fatalf("expected 2 animation frames preserved, got %d", len(anim.Image))
	}
	if anim.Delay[0] != 10 || anim.Delay[1] != 20 {
		t.Fatalf("frame delays altered: %v", anim.Delay)
	}
}

func TestUploadWebP(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	raw := makeMinimalWebP(t)
	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(raw), "Tiny WebP")
	if err != nil {
		t.Fatalf("Upload WebP failed: %v", err)
	}
	if m.MimeType != "image/webp" || !strings.HasSuffix(m.URL, ".webp") {
		t.Fatalf("unexpected WebP media: %+v", m)
	}
	if m.Width != 1 || m.Height != 1 {
		t.Fatalf("WebP dimensions = %dx%d, want 1x1", m.Width, m.Height)
	}

	stored, err := os.ReadFile(filepath.Join(svc.MediaDir(), fmt.Sprintf("%d.webp", m.ID)))
	if err != nil {
		t.Fatalf("read stored webp: %v", err)
	}
	if _, err := webp.Decode(bytes.NewReader(stored)); err != nil {
		t.Fatalf("stored webp failed decode: %v", err)
	}
}

func makeRIFFWebP(chunks ...struct {
	fourCC  string
	payload []byte
}) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	for _, c := range chunks {
		body.WriteString(c.fourCC)
		var lb [4]byte
		binary.LittleEndian.PutUint32(lb[:], uint32(len(c.payload)))
		body.Write(lb[:])
		body.Write(c.payload)
		if len(c.payload)%2 == 1 {
			body.WriteByte(0)
		}
	}
	out := make([]byte, 8+body.Len())
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(body.Len()))
	copy(out[8:], body.Bytes())
	return out
}

func TestUploadWebPStripsMetadataAndTrailingBytes(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	// Extract the verified 1x1 VP8 payload from makeMinimalWebP.
	minimal := makeMinimalWebP(t)
	if len(minimal) < 20 || string(minimal[12:16]) != "VP8 " {
		t.Fatalf("unexpected minimal webp fixture")
	}
	vp8Len := binary.LittleEndian.Uint32(minimal[16:20])
	vp8Payload := minimal[20 : 20+vp8Len]

	// Build a VP8X (1x1 with EXIF + XMP + ICCP flags set) + VP8 + EXIF + XMP + ICCP + trailing polyglot bytes.
	var vp8x [10]byte
	vp8x[0] = 0x20 | 0x08 | 0x04 // ICCP | EXIF | XMP
	// canvas 1x1 => (w-1)=0, (h-1)=0 (bytes 4..9 are zero).

	const (
		exifSecret = "WEBP_EXIF_GPS_41.8781_-87.6298"
		xmpSecret  = "<x:xmpmeta>WEBP_XMP_SECRET_CAMERA_SERIAL</x:xmpmeta>"
		iccpSecret = "WEBP_ICCP_PROFILE_SECRET"
		polyglot   = "<html><script>alert('trailing-polyglot')</script></html>"
	)
	raw := makeRIFFWebP(
		struct {
			fourCC  string
			payload []byte
		}{"VP8X", vp8x[:]},
		struct {
			fourCC  string
			payload []byte
		}{"ICCP", []byte(iccpSecret)},
		struct {
			fourCC  string
			payload []byte
		}{"VP8 ", vp8Payload},
		struct {
			fourCC  string
			payload []byte
		}{"EXIF", []byte(exifSecret)},
		struct {
			fourCC  string
			payload []byte
		}{"XMP ", []byte(xmpSecret)},
	)
	raw = append(raw, []byte(polyglot)...)

	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(raw), "WebP with metadata")
	if err != nil {
		t.Fatalf("Upload WebP with EXIF/XMP failed: %v", err)
	}
	if m.MimeType != "image/webp" || m.Width != 1 || m.Height != 1 {
		t.Fatalf("unexpected WebP result: %+v", m)
	}

	stored, err := os.ReadFile(filepath.Join(svc.MediaDir(), fmt.Sprintf("%d.webp", m.ID)))
	if err != nil {
		t.Fatalf("read stored webp: %v", err)
	}
	for _, secret := range []string{exifSecret, xmpSecret, iccpSecret, polyglot, "EXIF", "XMP ", "ICCP"} {
		if bytes.Contains(stored, []byte(secret)) {
			t.Fatalf("stored WebP still contains stripped marker %q", secret)
		}
	}
	decoded, err := webp.Decode(bytes.NewReader(stored))
	if err != nil {
		t.Fatalf("stored stripped WebP failed to decode: %v", err)
	}
	if decoded.Bounds().Dx() != 1 || decoded.Bounds().Dy() != 1 {
		t.Fatalf("decoded bounds = %v, want 1x1", decoded.Bounds())
	}
}

func TestUploadGIFStripsCommentXMPAndTrailingBytes(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	base := makeAnimatedGIF(t, 16, 16)
	if len(base) < 2 || base[len(base)-1] != 0x3B {
		t.Fatalf("expected animated GIF fixture ending with 0x3B trailer")
	}

	const (
		commentSecret  = "GIF_COMMENT_SECRET_LOCATION_DATA"
		xmpSecret      = "<x:xmpmeta>GIF_XMP_SECRET_METADATA</x:xmpmeta>"
		trailingSecret = "TRAILING_POLYGLOT_AFTER_GIF_EOF"
	)

	// Insert Comment Extension (0x21 0xFE) and XMP Application Extension (0x21 0xFF "XMP DataXMP")
	// right before the 0x3B trailer, and append trailing polyglot bytes after 0x3B.
	var crafted bytes.Buffer
	crafted.Write(base[:len(base)-1])

	// Comment Extension: 0x21 0xFE <len> <comment> 0x00
	crafted.Write([]byte{0x21, 0xFE, byte(len(commentSecret))})
	crafted.WriteString(commentSecret)
	crafted.WriteByte(0x00)

	// XMP Application Extension: 0x21 0xFF 0x0B "XMP DataXMP" <len> <xmp> 0x00
	crafted.Write([]byte{0x21, 0xFF, 0x0B})
	crafted.WriteString("XMP DataXMP")
	crafted.WriteByte(byte(len(xmpSecret)))
	crafted.WriteString(xmpSecret)
	crafted.WriteByte(0x00)

	// Trailer + trailing polyglot payload
	crafted.WriteByte(0x3B)
	crafted.WriteString(trailingSecret)

	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(crafted.Bytes()), "Clean GIF")
	if err != nil {
		t.Fatalf("Upload GIF with comment/XMP/trailing bytes failed: %v", err)
	}
	if m.MimeType != "image/gif" || m.Width != 16 || m.Height != 16 {
		t.Fatalf("unexpected GIF result: %+v", m)
	}

	stored, err := os.ReadFile(filepath.Join(svc.MediaDir(), fmt.Sprintf("%d.gif", m.ID)))
	if err != nil {
		t.Fatalf("read stored gif: %v", err)
	}
	for _, secret := range []string{commentSecret, xmpSecret, "XMP DataXMP", trailingSecret} {
		if bytes.Contains(stored, []byte(secret)) {
			t.Fatalf("stored GIF still contains stripped marker %q", secret)
		}
	}
	if len(stored) == 0 || stored[len(stored)-1] != 0x3B {
		t.Fatalf("stored GIF does not terminate cleanly at 0x3B trailer")
	}

	anim, err := gif.DecodeAll(bytes.NewReader(stored))
	if err != nil {
		t.Fatalf("stored stripped GIF failed to decode: %v", err)
	}
	if len(anim.Image) != 2 || anim.Delay[0] != 10 || anim.Delay[1] != 20 {
		t.Fatalf("animation frames/delays altered: frames=%d delays=%v", len(anim.Image), anim.Delay)
	}
}

func TestUploadRejections(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	t.Run("plain text rejected", func(t *testing.T) {
		_, err := svc.Upload(ctx, ownerID, strings.NewReader("just plain text"), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("html payload rejected", func(t *testing.T) {
		_, err := svc.Upload(ctx, ownerID, strings.NewReader("<html><script>alert(1)</script></html>"), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("corrupted jpeg rejected", func(t *testing.T) {
		corrupt := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xDE, 0xAD}
		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(corrupt), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("empty upload rejected", func(t *testing.T) {
		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(nil), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("oversized >10MB rejected with 413", func(t *testing.T) {
		big := io.LimitReader(zeroReader{}, MaxUploadBytes+1)
		_, err := svc.Upload(ctx, ownerID, big, "")
		assertAppErrStatus(t, err, http.StatusRequestEntityTooLarge)
	})

	t.Run("alt_text exceeding 1000 graphemes rejected", func(t *testing.T) {
		raw := makePNGWithTextChunk(t, 4, 4, "ok")
		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(raw), strings.Repeat("a", MaxAltTextGraphemes+1))
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("dimensions exceeding 8192 rejected", func(t *testing.T) {
		// Minimal PNG signature + IHDR declaring 9000x10 pixels.
		var buf bytes.Buffer
		buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
		ihdrData := make([]byte, 13)
		binary.BigEndian.PutUint32(ihdrData[0:4], 9000)
		binary.BigEndian.PutUint32(ihdrData[4:8], 10)
		ihdrData[8] = 8 // bit depth
		ihdrData[9] = 2 // RGB
		_ = binary.Write(&buf, binary.BigEndian, uint32(13))
		buf.Write([]byte("IHDR"))
		buf.Write(ihdrData)
		crcInput := append([]byte("IHDR"), ihdrData...)
		_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(crcInput))

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(buf.Bytes()), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("pixel count exceeding 32MP rejected before decode", func(t *testing.T) {
		// Minimal PNG header declaring 6000x6000 = 36,000,000 pixels (> MaxTotalPixels)
		// while each individual dimension stays within MaxDimension (8192).
		var buf bytes.Buffer
		buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
		ihdrData := make([]byte, 13)
		binary.BigEndian.PutUint32(ihdrData[0:4], 6000)
		binary.BigEndian.PutUint32(ihdrData[4:8], 6000)
		ihdrData[8] = 8
		ihdrData[9] = 2
		_ = binary.Write(&buf, binary.BigEndian, uint32(13))
		buf.Write([]byte("IHDR"))
		buf.Write(ihdrData)
		crcInput := append([]byte("IHDR"), ihdrData...)
		_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(crcInput))

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(buf.Bytes()), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("GIF dimensions exceeding 2048 rejected before decode", func(t *testing.T) {
		// Minimal GIF89a header declaring 3000x100 logical screen.
		var buf bytes.Buffer
		buf.WriteString("GIF89a")
		_ = binary.Write(&buf, binary.LittleEndian, uint16(3000))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(100))
		buf.Write([]byte{0x00, 0x00, 0x00, 0x3B})

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(buf.Bytes()), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("GIF exceeding 300 frames rejected before decode", func(t *testing.T) {
		pal := color.Palette{
			color.RGBA{0, 0, 0, 255},
			color.RGBA{255, 255, 255, 255},
		}
		frame := image.NewPaletted(image.Rect(0, 0, 2, 2), pal)
		anim := &gif.GIF{
			Image: make([]*image.Paletted, MaxGIFFrames+1),
			Delay: make([]int, MaxGIFFrames+1),
		}
		for i := range anim.Image {
			anim.Image[i] = frame
			anim.Delay[i] = 1
		}
		var buf bytes.Buffer
		if err := gif.EncodeAll(&buf, anim); err != nil {
			t.Fatalf("encode many-frame gif: %v", err)
		}

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(buf.Bytes()), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("GIF cumulative pixels exceeding 32MP rejected before decode", func(t *testing.T) {
		// Craft a minimal GIF89a with 10 frames each declaring 2000x2000 (4,000,000 pixels per frame;
		// each frame is <= MaxGIFDimension and 10 <= MaxGIFFrames, but cumulative pixels = 40,000,000
		// > MaxTotalPixels of 33,554,432). Must be rejected by validateGIFPreDecode before gif.DecodeAll.
		var buf bytes.Buffer
		buf.WriteString("GIF89a")
		// Logical Screen Descriptor: 2000x2000, GCT flag=1 with 2 colors (size=0 => 2 entries = 6 bytes).
		_ = binary.Write(&buf, binary.LittleEndian, uint16(2000))
		_ = binary.Write(&buf, binary.LittleEndian, uint16(2000))
		buf.Write([]byte{0x80, 0x00, 0x00})
		// Global Color Table (2 RGB entries = 6 bytes).
		buf.Write([]byte{0x00, 0x00, 0x00, 0xFF, 0xFF, 0xFF})

		for i := 0; i < 10; i++ {
			buf.WriteByte(0x2C)                                    // Image Separator
			_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // Left
			_ = binary.Write(&buf, binary.LittleEndian, uint16(0)) // Top
			_ = binary.Write(&buf, binary.LittleEndian, uint16(2000))
			_ = binary.Write(&buf, binary.LittleEndian, uint16(2000))
			buf.WriteByte(0x00) // Packed: no LCT
			buf.WriteByte(0x02) // LZW min code size
			buf.WriteByte(0x02) // Sub-block length = 2
			buf.Write([]byte{0x4C, 0x01})
			buf.WriteByte(0x00) // Sub-block terminator
		}
		buf.WriteByte(0x3B) // Trailer

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(buf.Bytes()), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("WebP VP8X 1x1 + VP8L 16384x16384 OOM bomb rejected before decode", func(t *testing.T) {
		// Craft a ~50-byte WebP whose VP8X header lies about a 1x1 canvas so image.DecodeConfig
		// reports 1x1, while the embedded VP8L bitstream declares 16384x16384 (1 GiB RGBA).
		// validateWebPPreDecode must reject it before webp.Decode allocates any buffer.
		var vp8x [10]byte // 1x1 canvas: (w-1)=0, (h-1)=0

		var vp8l [6]byte
		vp8l[0] = 0x2F // VP8L signature
		// 14-bit width-1 = 16383 (0x3FFF), 14-bit height-1 = 16383 (0x3FFF), alpha=0, version=0
		bits := uint32(0x3FFF) | (uint32(0x3FFF) << 14)
		binary.LittleEndian.PutUint32(vp8l[1:5], bits)
		vp8l[5] = 0x00

		bomb := makeRIFFWebP(
			struct {
				fourCC  string
				payload []byte
			}{"VP8X", vp8x[:]},
			struct {
				fourCC  string
				payload []byte
			}{"VP8L", vp8l[:]},
		)
		if len(bomb) > 64 {
			t.Fatalf("expected tiny bomb payload, got %d bytes", len(bomb))
		}

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(bomb), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("WebP VP8X dimension mismatch rejected before decode", func(t *testing.T) {
		minimal := makeMinimalWebP(t)
		vp8Len := binary.LittleEndian.Uint32(minimal[16:20])
		vp8Payload := minimal[20 : 20+vp8Len]

		// VP8X declares 10x10 while VP8 frame is 1x1.
		var vp8x [10]byte
		vp8x[4] = 9
		vp8x[7] = 9
		mismatched := makeRIFFWebP(
			struct {
				fourCC  string
				payload []byte
			}{"VP8X", vp8x[:]},
			struct {
				fourCC  string
				payload []byte
			}{"VP8 ", vp8Payload},
		)

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(mismatched), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})

	t.Run("WebP animated ANIM/ANMF rejected before decode", func(t *testing.T) {
		var vp8x [10]byte
		vp8x[0] = 0x02 // Animation flag
		anim := makeRIFFWebP(
			struct {
				fourCC  string
				payload []byte
			}{"VP8X", vp8x[:]},
			struct {
				fourCC  string
				payload []byte
			}{"ANIM", make([]byte, 6)},
		)

		_, err := svc.Upload(ctx, ownerID, bytes.NewReader(anim), "")
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	})
}

func TestValidateOwnershipAndBatchGetByPostIDs(t *testing.T) {
	svc, pool, sf, owner1 := setupMediaTest(t)
	ctx := context.Background()
	owner2 := insertTestUser(t, ctx, pool, sf)

	pngBytes := makePNGWithTextChunk(t, 16, 16, "batch")
	m1, err := svc.Upload(ctx, owner1, bytes.NewReader(pngBytes), "first")
	if err != nil {
		t.Fatalf("upload m1: %v", err)
	}
	m2, err := svc.Upload(ctx, owner1, bytes.NewReader(pngBytes), "second")
	if err != nil {
		t.Fatalf("upload m2: %v", err)
	}
	m3, err := svc.Upload(ctx, owner1, bytes.NewReader(pngBytes), "third")
	if err != nil {
		t.Fatalf("upload m3: %v", err)
	}
	otherMedia, err := svc.Upload(ctx, owner2, bytes.NewReader(pngBytes), "other")
	if err != nil {
		t.Fatalf("upload otherMedia: %v", err)
	}

	// Ownership checks
	if err := svc.ValidateOwnership(ctx, owner1, []int64{m1.ID, m2.ID, m3.ID}); err != nil {
		t.Fatalf("expected valid ownership, got %v", err)
	}
	if err := svc.ValidateOwnership(ctx, owner1, []int64{m1.ID, otherMedia.ID}); err == nil {
		t.Fatalf("expected forbidden for other user's media")
	} else {
		assertAppErrStatus(t, err, http.StatusForbidden)
	}
	if err := svc.ValidateOwnership(ctx, owner1, []int64{m1.ID, 9999999999999999}); err == nil {
		t.Fatalf("expected not found for missing media")
	} else {
		assertAppErrStatus(t, err, http.StatusNotFound)
	}
	if err := svc.ValidateOwnership(ctx, owner1, []int64{m1.ID, m1.ID}); err == nil {
		t.Fatalf("expected validation error for duplicate media IDs")
	} else {
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	}
	if err := svc.ValidateOwnership(ctx, owner1, []int64{1, 2, 3, 4, 5}); err == nil {
		t.Fatalf("expected validation error for >4 media IDs")
	} else {
		assertAppErrStatus(t, err, http.StatusUnprocessableEntity)
	}

	// Create 2 posts and attach media in shuffled insert order to verify ORDER BY position ASC
	post1 := sf.MustNextID()
	post2 := sf.MustNextID()
	postEmpty := sf.MustNextID()

	for _, pid := range []int64{post1, post2} {
		_, err := pool.Exec(ctx, `
			INSERT INTO posts (id, author_id, body, conversation_id)
			VALUES ($1, $2, 'post with media', $1)
		`, pid, owner1)
		if err != nil {
			t.Fatalf("insert test post %d: %v", pid, err)
		}
	}

	// Insert post1 attachments out of order: pos 2, pos 0, pos 1
	attachments := []struct {
		postID  int64
		mediaID int64
		pos     int16
	}{
		{post1, m3.ID, 2},
		{post1, m1.ID, 0},
		{post1, m2.ID, 1},
		{post2, otherMedia.ID, 0},
	}
	for _, a := range attachments {
		if _, err := pool.Exec(ctx, `
			INSERT INTO post_media (post_id, media_id, position)
			VALUES ($1, $2, $3)
		`, a.postID, a.mediaID, a.pos); err != nil {
			t.Fatalf("insert post_media: %v", err)
		}
	}

	got, err := svc.BatchGetByPostIDs(ctx, []int64{post1, post2, postEmpty})
	if err != nil {
		t.Fatalf("BatchGetByPostIDs: %v", err)
	}

	if len(got[post1]) != 3 {
		t.Fatalf("post1 media len = %d, want 3", len(got[post1]))
	}
	if got[post1][0].ID != m1.ID || got[post1][1].ID != m2.ID || got[post1][2].ID != m3.ID {
		t.Fatalf("post1 media not ordered by position ASC: %+v", got[post1])
	}
	if len(got[post2]) != 1 || got[post2][0].ID != otherMedia.ID {
		t.Fatalf("post2 media unexpected: %+v", got[post2])
	}
	if len(got[postEmpty]) != 0 {
		t.Fatalf("postEmpty should have 0 media, got %d", len(got[postEmpty]))
	}
}

func TestServeHTTPAndPathTraversalProtection(t *testing.T) {
	svc, _, _, ownerID := setupMediaTest(t)
	ctx := context.Background()

	jpg := makeJPEGWithExif(t, 20, 20, "exif")
	m, err := svc.Upload(ctx, ownerID, bytes.NewReader(jpg), "served")
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	// Valid GET
	req := httptest.NewRequest(http.MethodGet, m.URL, nil)
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", m.URL, rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", nosniff)
	}
	if rec.Body.Len() == 0 {
		t.Fatalf("expected non-empty response body")
	}

	// Valid HEAD
	headReq := httptest.NewRequest(http.MethodHead, m.URL, nil)
	headRec := httptest.NewRecorder()
	svc.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD status = %d, want 200", headRec.Code)
	}

	// Disallowed method
	postReq := httptest.NewRequest(http.MethodPost, m.URL, nil)
	postRec := httptest.NewRecorder()
	svc.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", postRec.Code)
	}

	// Valid local SVG served with sandbox CSP
	svgPath := filepath.Join(svc.MediaDir(), "123456.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16"></svg>`), 0o644); err != nil {
		t.Fatalf("write svg: %v", err)
	}
	svgReq := httptest.NewRequest(http.MethodGet, "/media/123456.svg", nil)
	svgRec := httptest.NewRecorder()
	svc.ServeHTTP(svgRec, svgReq)
	if svgRec.Code != http.StatusOK {
		t.Fatalf("GET svg status = %d, want 200", svgRec.Code)
	}
	if !strings.Contains(svgRec.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("expected sandbox CSP header for SVG, got %q", svgRec.Header().Get("Content-Security-Policy"))
	}

	// Missing valid filename -> 404
	missReq := httptest.NewRequest(http.MethodGet, "/media/999999999999999999.jpg", nil)
	missRec := httptest.NewRecorder()
	svc.ServeHTTP(missRec, missReq)
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("missing file status = %d, want 404", missRec.Code)
	}

	// Path traversal and malformed filenames -> 400
	badPaths := []string{
		"/media/../../etc/passwd",
		"/media/..%2f..%2fetc%2fpasswd",
		"/media/12345.jpg/../../etc/passwd",
		"/media/subdir/12345.jpg",
		"/media/notdigits.jpg",
		"/media/12345.exe",
		"/media/12345.html",
		"/media/.env",
		"/media/",
	}
	for _, p := range badPaths {
		badReq := httptest.NewRequest(http.MethodGet, p, nil)
		badRec := httptest.NewRecorder()
		svc.ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest {
			t.Fatalf("path %q status = %d, want 400", p, badRec.Code)
		}
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func assertAppErrStatus(t *testing.T, err error, wantStatus int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error with status %d, got nil", wantStatus)
	}
	var appErr *model.AppError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected *model.AppError, got %T (%v)", err, err)
	}
	if appErr.Status != wantStatus {
		t.Fatalf("AppError.Status = %d, want %d (err=%v)", appErr.Status, wantStatus, appErr)
	}
}
