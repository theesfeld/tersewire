package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rivo/uniseg"
	"golang.org/x/image/vp8"
	"golang.org/x/image/webp"

	"github.com/theesfeld/tersewire/internal/model"
	"github.com/theesfeld/tersewire/internal/snowflake"
)

const (
	// MaxUploadBytes is the maximum allowed raw media upload size (10 MiB).
	MaxUploadBytes = 10 << 20
	// MaxDimension is the maximum allowed image width or height in pixels.
	MaxDimension = 8192
	// MaxTotalPixels is the maximum allowed decoded pixel count (32 MP) to guard against decompression bombs.
	MaxTotalPixels = 33_554_432
	// MaxGIFDimension is the maximum allowed width or height in pixels for GIF images.
	MaxGIFDimension = 2048
	// MaxGIFFrames is the maximum allowed number of frames in an animated GIF.
	MaxGIFFrames = 300
	// MaxAltTextGraphemes is the maximum allowed length of alt_text.
	MaxAltTextGraphemes = 1000
	// MaxMediaPerPost is the maximum number of media attachments per post.
	MaxMediaPerPost = 4
	// jpegEncodeQuality is the re-encoding quality used when stripping EXIF metadata.
	jpegEncodeQuality = 88
)

var validFilenameRe = regexp.MustCompile(`^[0-9]+\.(jpg|png|gif|webp|svg)$`)

var extToContentType = map[string]string{
	".jpg":  "image/jpeg",
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
	".svg":  "image/svg+xml",
}

// Service manages 100% local-disk media uploads, metadata persistence, and safe static serving.
type Service struct {
	db       *pgxpool.Pool
	sf       *snowflake.Generator
	mediaDir string
}

// New creates a media Service and ensures mediaDir exists on disk.
func New(db *pgxpool.Pool, sf *snowflake.Generator, mediaDir string) (*Service, error) {
	if strings.TrimSpace(mediaDir) == "" {
		mediaDir = "./data/media"
	}
	cleanDir, err := filepath.Abs(filepath.Clean(mediaDir))
	if err != nil {
		return nil, fmt.Errorf("resolve media dir: %w", err)
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return nil, fmt.Errorf("create media dir %q: %w", cleanDir, err)
	}
	return &Service{
		db:       db,
		sf:       sf,
		mediaDir: cleanDir,
	}, nil
}

// MediaDir returns the resolved absolute directory where media files are stored.
func (s *Service) MediaDir() string {
	return s.mediaDir
}

// Upload validates, strips EXIF metadata (for JPEG/PNG), atomically writes to local disk,
// and persists a media row in PostgreSQL.
func (s *Service) Upload(ctx context.Context, ownerID int64, r io.Reader, altText string) (*model.Media, error) {
	if r == nil {
		return nil, model.ErrValidation("media file is required")
	}
	if err := validateAltText(altText); err != nil {
		return nil, err
	}

	raw, err := io.ReadAll(io.LimitReader(r, MaxUploadBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read media upload: %w", err)
	}
	if len(raw) == 0 {
		return nil, model.ErrValidation("media file is empty")
	}
	if len(raw) > MaxUploadBytes {
		return nil, model.NewAppError(
			http.StatusRequestEntityTooLarge,
			model.ErrCodeValidationError,
			"media file exceeds maximum size of 10MB",
		)
	}

	outBytes, mimeType, ext, width, height, err := sanitizeImage(raw)
	if err != nil {
		return nil, err
	}
	if len(outBytes) > MaxUploadBytes {
		return nil, model.NewAppError(
			http.StatusRequestEntityTooLarge,
			model.ErrCodeValidationError,
			"processed media file exceeds maximum size of 10MB",
		)
	}

	id, err := s.sf.NextID()
	if err != nil {
		return nil, fmt.Errorf("generate media snowflake id: %w", err)
	}

	storageKey := fmt.Sprintf("%d.%s", id, ext)
	finalPath := filepath.Join(s.mediaDir, storageKey)

	if err := writeFileAtomic(s.mediaDir, finalPath, outBytes); err != nil {
		return nil, fmt.Errorf("write media file: %w", err)
	}

	_, err = s.db.Exec(ctx, `
		INSERT INTO media (id, owner_id, storage_key, mime_type, width, height, size_bytes, alt_text)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`, id, ownerID, storageKey, mimeType, width, height, len(outBytes), altText)
	if err != nil {
		_ = os.Remove(finalPath)
		return nil, fmt.Errorf("insert media row: %w", err)
	}

	return &model.Media{
		ID:       id,
		URL:      fmt.Sprintf("/media/%s", storageKey),
		MimeType: mimeType,
		Width:    width,
		Height:   height,
		AltText:  altText,
	}, nil
}

// SaveGeneratedPNG is a convenience wrapper for persisting locally generated PNG assets
// such as seeded avatars, banners, and post imagery.
func (s *Service) SaveGeneratedPNG(ctx context.Context, ownerID int64, data []byte, altText string) (*model.Media, error) {
	if len(data) == 0 {
		return nil, model.ErrValidation("generated PNG data is empty")
	}
	if http.DetectContentType(data) != "image/png" {
		return nil, model.ErrValidation("generated image data must be a valid PNG")
	}
	return s.Upload(ctx, ownerID, bytes.NewReader(data), altText)
}

// GetByID fetches a single media metadata record by Snowflake ID.
func (s *Service) GetByID(ctx context.Context, id int64) (*model.Media, error) {
	var (
		m          model.Media
		storageKey string
	)
	err := s.db.QueryRow(ctx, `
		SELECT id, storage_key, mime_type, width, height, alt_text
		FROM media
		WHERE id = $1
	`, id).Scan(&m.ID, &storageKey, &m.MimeType, &m.Width, &m.Height, &m.AltText)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, model.ErrNotFound("media not found")
		}
		return nil, fmt.Errorf("get media by id: %w", err)
	}
	m.URL = fmt.Sprintf("/media/%s", storageKey)
	return &m, nil
}

// ValidateOwnership verifies that all mediaIDs exist, are unique, do not exceed 4 items,
// and are owned by ownerID.
func (s *Service) ValidateOwnership(ctx context.Context, ownerID int64, mediaIDs []int64) error {
	if len(mediaIDs) == 0 {
		return nil
	}
	if len(mediaIDs) > MaxMediaPerPost {
		return model.ErrValidation(fmt.Sprintf("at most %d media attachments are allowed per post", MaxMediaPerPost))
	}

	seen := make(map[int64]struct{}, len(mediaIDs))
	for _, id := range mediaIDs {
		if id <= 0 {
			return model.ErrValidation("invalid media id")
		}
		if _, dup := seen[id]; dup {
			return model.ErrValidation("duplicate media IDs are not allowed")
		}
		seen[id] = struct{}{}
	}

	rows, err := s.db.Query(ctx, `
		SELECT id, owner_id
		FROM media
		WHERE id = ANY($1::bigint[])
	`, mediaIDs)
	if err != nil {
		return fmt.Errorf("validate media ownership: %w", err)
	}
	defer rows.Close()

	owners := make(map[int64]int64, len(mediaIDs))
	for rows.Next() {
		var id, rowOwnerID int64
		if err := rows.Scan(&id, &rowOwnerID); err != nil {
			return fmt.Errorf("scan media ownership: %w", err)
		}
		owners[id] = rowOwnerID
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate media ownership: %w", err)
	}

	for _, id := range mediaIDs {
		rowOwnerID, ok := owners[id]
		if !ok {
			return model.ErrNotFound("one or more media attachments were not found")
		}
		if rowOwnerID != ownerID {
			return model.ErrForbidden("cannot attach media owned by another user")
		}
	}
	return nil
}

// BatchGetByPostIDs fetches media attachments for all given postIDs in a single SQL query,
// preserving attachment position ASC order for each post.
func (s *Service) BatchGetByPostIDs(ctx context.Context, postIDs []int64) (map[int64][]model.Media, error) {
	result := make(map[int64][]model.Media, len(postIDs))
	if len(postIDs) == 0 {
		return result, nil
	}

	rows, err := s.db.Query(ctx, `
		SELECT pm.post_id, m.id, m.storage_key, m.mime_type, m.width, m.height, m.alt_text
		FROM post_media pm
		INNER JOIN media m ON m.id = pm.media_id
		WHERE pm.post_id = ANY($1::bigint[])
		ORDER BY pm.post_id ASC, pm.position ASC
	`, postIDs)
	if err != nil {
		return nil, fmt.Errorf("batch get media by post ids: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			postID     int64
			m          model.Media
			storageKey string
		)
		if err := rows.Scan(&postID, &m.ID, &storageKey, &m.MimeType, &m.Width, &m.Height, &m.AltText); err != nil {
			return nil, fmt.Errorf("scan post media row: %w", err)
		}
		m.URL = fmt.Sprintf("/media/%s", storageKey)
		result[postID] = append(result[postID], m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate post media rows: %w", err)
	}

	return result, nil
}

// ServeHTTP safely serves local media files under /media/{filename} with immutable caching
// and strict filename validation to prevent path traversal.
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// Reject any raw-path traversal attempts (e.g. encoded slashes or dots) before decoding.
	if r.URL.RawPath != "" && !isValidMediaRequestPath(r.URL.RawPath) {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	filename, ok := extractSafeFilename(r.URL.Path)
	if !ok {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	fullPath := filepath.Join(s.mediaDir, filename)
	// Defense-in-depth: ensure the resolved path stays strictly inside mediaDir.
	if filepath.Dir(fullPath) != s.mediaDir {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}

	f, err := os.Open(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
			return
		}
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
		return
	}

	ext := strings.ToLower(filepath.Ext(filename))
	if ct, ok := extToContentType[ext]; ok {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	if ext == ".svg" {
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}

	http.ServeContent(w, r, filename, info.ModTime(), f)
}

func validateAltText(altText string) error {
	if altText == "" {
		return nil
	}
	if uniseg.GraphemeClusterCount(altText) > MaxAltTextGraphemes || utf8.RuneCountInString(altText) > MaxAltTextGraphemes {
		return model.ErrValidation(fmt.Sprintf("alt_text exceeds maximum length of %d characters", MaxAltTextGraphemes))
	}
	return nil
}

func sanitizeImage(raw []byte) (out []byte, mimeType string, ext string, width int, height int, err error) {
	detected := http.DetectContentType(raw)
	switch detected {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
	default:
		return nil, "", "", 0, 0, model.ErrValidation("unsupported media type; allowed formats are JPEG, PNG, GIF, and WebP")
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", "", 0, 0, model.ErrValidation("invalid or corrupted image file")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, "", "", 0, 0, model.ErrValidation("invalid image dimensions")
	}
	if cfg.Width > MaxDimension || cfg.Height > MaxDimension {
		return nil, "", "", 0, 0, model.ErrValidation(
			fmt.Sprintf("image dimensions %dx%d exceed maximum %dx%d", cfg.Width, cfg.Height, MaxDimension, MaxDimension),
		)
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxTotalPixels {
		return nil, "", "", 0, 0, model.ErrValidation(
			fmt.Sprintf("image pixel count %dx%d exceeds maximum %d pixels", cfg.Width, cfg.Height, MaxTotalPixels),
		)
	}

	switch detected {
	case "image/jpeg":
		if format != "jpeg" {
			return nil, "", "", 0, 0, model.ErrValidation("image header does not match JPEG content")
		}
		img, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, "", "", 0, 0, model.ErrValidation("failed to decode JPEG image")
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegEncodeQuality}); err != nil {
			return nil, "", "", 0, 0, fmt.Errorf("re-encode jpeg: %w", err)
		}
		bounds := img.Bounds()
		return buf.Bytes(), "image/jpeg", "jpg", bounds.Dx(), bounds.Dy(), nil

	case "image/png":
		if format != "png" {
			return nil, "", "", 0, 0, model.ErrValidation("image header does not match PNG content")
		}
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return nil, "", "", 0, 0, model.ErrValidation("failed to decode PNG image")
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, "", "", 0, 0, fmt.Errorf("re-encode png: %w", err)
		}
		bounds := img.Bounds()
		return buf.Bytes(), "image/png", "png", bounds.Dx(), bounds.Dy(), nil

	case "image/gif":
		if format != "gif" {
			return nil, "", "", 0, 0, model.ErrValidation("image header does not match GIF content")
		}
		if cfg.Width > MaxGIFDimension || cfg.Height > MaxGIFDimension {
			return nil, "", "", 0, 0, model.ErrValidation(
				fmt.Sprintf("GIF dimensions %dx%d exceed maximum %dx%d", cfg.Width, cfg.Height, MaxGIFDimension, MaxGIFDimension),
			)
		}
		cleanGIF, err := validateGIFPreDecode(raw)
		if err != nil {
			return nil, "", "", 0, 0, err
		}
		anim, err := gif.DecodeAll(bytes.NewReader(cleanGIF))
		if err != nil || len(anim.Image) == 0 {
			return nil, "", "", 0, 0, model.ErrValidation("failed to decode GIF image")
		}
		if len(anim.Image) > MaxGIFFrames {
			return nil, "", "", 0, 0, model.ErrValidation(
				fmt.Sprintf("GIF frame count %d exceeds maximum %d frames", len(anim.Image), MaxGIFFrames),
			)
		}
		for _, frame := range anim.Image {
			b := frame.Bounds()
			if b.Dx() > MaxGIFDimension || b.Dy() > MaxGIFDimension {
				return nil, "", "", 0, 0, model.ErrValidation("GIF frame dimensions exceed maximum allowed size")
			}
		}
		// Preserve validated, metadata-stripped GIF frames intact so animated GIFs stay animated.
		return cleanGIF, "image/gif", "gif", cfg.Width, cfg.Height, nil

	case "image/webp":
		if format != "webp" {
			return nil, "", "", 0, 0, model.ErrValidation("image header does not match WebP content")
		}
		cleanWebP, webpW, webpH, err := validateWebPPreDecode(raw)
		if err != nil {
			return nil, "", "", 0, 0, err
		}
		img, err := webp.Decode(bytes.NewReader(cleanWebP))
		if err != nil {
			return nil, "", "", 0, 0, model.ErrValidation("failed to decode WebP image")
		}
		bounds := img.Bounds()
		if bounds.Dx() != webpW || bounds.Dy() != webpH {
			return nil, "", "", 0, 0, model.ErrValidation("WebP decoded dimensions do not match header")
		}
		if bounds.Dx() > MaxDimension || bounds.Dy() > MaxDimension || int64(bounds.Dx())*int64(bounds.Dy()) > MaxTotalPixels {
			return nil, "", "", 0, 0, model.ErrValidation("WebP dimensions exceed maximum allowed size")
		}
		// Return minimal re-emitted RIFF WebP with EXIF/XMP/ICCP and trailing polyglot bytes stripped.
		return cleanWebP, "image/webp", "webp", bounds.Dx(), bounds.Dy(), nil
	}

	return nil, "", "", 0, 0, model.ErrValidation("unsupported media type")
}

// validateWebPPreDecode strictly parses a RIFF WEBP container before webp.Decode allocates
// pixel buffers. It rejects malformed/truncated chunks, animated WebP (ANIM/ANMF),
// oversized VP8/VP8L bitstreams, and VP8X canvas-vs-frame dimension mismatches (preventing
// 1x1 VP8X + 16384x16384 VP8L OOM bombs), and re-emits a minimal clean RIFF WEBP containing
// only the verified image chunks (stripping EXIF, XMP, ICCP, ancillary chunks, and trailing bytes).
func validateWebPPreDecode(raw []byte) (clean []byte, width int, height int, err error) {
	if len(raw) < 12 {
		return nil, 0, 0, model.ErrValidation("invalid or truncated WebP image")
	}
	if string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		return nil, 0, 0, model.ErrValidation("invalid WebP header")
	}

	riffSize := binary.LittleEndian.Uint32(raw[4:8])
	if riffSize < 4 {
		return nil, 0, 0, model.ErrValidation("invalid WebP container size")
	}
	riffEnd := uint64(8) + uint64(riffSize)
	if riffEnd > uint64(len(raw)) {
		return nil, 0, 0, model.ErrValidation("truncated WebP image")
	}

	var (
		hasVP8X     bool
		vp8xW       int
		vp8xH       int
		hasALPH     bool
		alphPayload []byte
		hasVP8      bool
		vp8Payload  []byte
		hasVP8L     bool
		vp8lPayload []byte
		frameW      int
		frameH      int
		chunkIdx    int
	)

	pos := uint64(12)
	for pos < riffEnd {
		if pos+8 > riffEnd {
			return nil, 0, 0, model.ErrValidation("truncated WebP chunk header")
		}
		fourCC := string(raw[pos : pos+4])
		chunkLen := uint64(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		dataStart := pos + 8
		dataEnd := dataStart + chunkLen
		if dataEnd > riffEnd {
			return nil, 0, 0, model.ErrValidation("truncated WebP chunk payload")
		}
		payload := raw[dataStart:dataEnd]
		pos = dataEnd
		if chunkLen%2 == 1 {
			if pos+1 > riffEnd {
				return nil, 0, 0, model.ErrValidation("truncated WebP chunk padding")
			}
			pos++
		}

		switch fourCC {
		case "VP8X":
			if chunkIdx != 0 || hasVP8X || len(payload) != 10 {
				return nil, 0, 0, model.ErrValidation("invalid WebP VP8X header")
			}
			flags := payload[0]
			if flags&0x02 != 0 {
				return nil, 0, 0, model.ErrValidation("animated WebP images are not supported")
			}
			vp8xW = int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
			vp8xH = int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
			if vp8xW <= 0 || vp8xH <= 0 || vp8xW > MaxDimension || vp8xH > MaxDimension {
				return nil, 0, 0, model.ErrValidation(
					fmt.Sprintf("WebP dimensions %dx%d exceed maximum %dx%d", vp8xW, vp8xH, MaxDimension, MaxDimension),
				)
			}
			if int64(vp8xW)*int64(vp8xH) > MaxTotalPixels {
				return nil, 0, 0, model.ErrValidation(
					fmt.Sprintf("WebP pixel count %dx%d exceeds maximum %d pixels", vp8xW, vp8xH, MaxTotalPixels),
				)
			}
			hasVP8X = true

		case "ANIM", "ANMF":
			return nil, 0, 0, model.ErrValidation("animated WebP images are not supported")

		case "ALPH":
			if !hasVP8X || hasALPH || hasVP8 || hasVP8L {
				return nil, 0, 0, model.ErrValidation("invalid WebP ALPH chunk placement")
			}
			if len(payload) < 1 || (payload[0]&0x03) > 1 {
				return nil, 0, 0, model.ErrValidation("invalid WebP ALPH chunk header")
			}
			hasALPH = true
			alphPayload = payload

		case "VP8 ":
			if hasVP8 || hasVP8L {
				return nil, 0, 0, model.ErrValidation("WebP image contains multiple image chunks")
			}
			dec := vp8.NewDecoder()
			dec.Init(bytes.NewReader(payload), len(payload))
			fh, decErr := dec.DecodeFrameHeader()
			if decErr != nil || !fh.KeyFrame || fh.Width <= 0 || fh.Height <= 0 {
				return nil, 0, 0, model.ErrValidation("invalid WebP VP8 bitstream header")
			}
			if fh.Width > MaxDimension || fh.Height > MaxDimension {
				return nil, 0, 0, model.ErrValidation(
					fmt.Sprintf("WebP dimensions %dx%d exceed maximum %dx%d", fh.Width, fh.Height, MaxDimension, MaxDimension),
				)
			}
			if int64(fh.Width)*int64(fh.Height) > MaxTotalPixels {
				return nil, 0, 0, model.ErrValidation(
					fmt.Sprintf("WebP pixel count %dx%d exceeds maximum %d pixels", fh.Width, fh.Height, MaxTotalPixels),
				)
			}
			hasVP8 = true
			vp8Payload = payload
			frameW = fh.Width
			frameH = fh.Height

		case "VP8L":
			if hasVP8 || hasVP8L || hasALPH {
				return nil, 0, 0, model.ErrValidation("WebP image contains incompatible image chunks")
			}
			if len(payload) < 5 || payload[0] != 0x2F {
				return nil, 0, 0, model.ErrValidation("invalid WebP VP8L bitstream header")
			}
			bits := binary.LittleEndian.Uint32(payload[1:5])
			if (bits>>29)&0x7 != 0 {
				return nil, 0, 0, model.ErrValidation("unsupported WebP VP8L version")
			}
			w := int(bits&0x3FFF) + 1
			h := int((bits>>14)&0x3FFF) + 1
			if w <= 0 || h <= 0 || w > MaxDimension || h > MaxDimension {
				return nil, 0, 0, model.ErrValidation(
					fmt.Sprintf("WebP dimensions %dx%d exceed maximum %dx%d", w, h, MaxDimension, MaxDimension),
				)
			}
			if int64(w)*int64(h) > MaxTotalPixels {
				return nil, 0, 0, model.ErrValidation(
					fmt.Sprintf("WebP pixel count %dx%d exceeds maximum %d pixels", w, h, MaxTotalPixels),
				)
			}
			hasVP8L = true
			vp8lPayload = payload
			frameW = w
			frameH = h

		default:
			// Strip EXIF, XMP, ICCP, and any other metadata/ancillary chunks.
		}
		chunkIdx++
	}

	if !hasVP8 && !hasVP8L {
		return nil, 0, 0, model.ErrValidation("WebP image contains no VP8 or VP8L bitstream")
	}
	if hasVP8X && (vp8xW != frameW || vp8xH != frameH) {
		return nil, 0, 0, model.ErrValidation("WebP VP8X canvas dimensions do not match bitstream dimensions")
	}

	var body bytes.Buffer
	body.WriteString("WEBP")
	if hasVP8L {
		writeRIFFChunk(&body, "VP8L", vp8lPayload)
	} else {
		if hasALPH {
			var vp8x [10]byte
			vp8x[0] = 0x10 // Alpha flag only; EXIF, XMP, ICCP, and Animation flags cleared.
			wMinus1 := uint32(frameW - 1)
			hMinus1 := uint32(frameH - 1)
			vp8x[4] = byte(wMinus1)
			vp8x[5] = byte(wMinus1 >> 8)
			vp8x[6] = byte(wMinus1 >> 16)
			vp8x[7] = byte(hMinus1)
			vp8x[8] = byte(hMinus1 >> 8)
			vp8x[9] = byte(hMinus1 >> 16)
			writeRIFFChunk(&body, "VP8X", vp8x[:])
			writeRIFFChunk(&body, "ALPH", alphPayload)
		}
		writeRIFFChunk(&body, "VP8 ", vp8Payload)
	}

	out := make([]byte, 8+body.Len())
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(body.Len()))
	copy(out[8:], body.Bytes())
	return out, frameW, frameH, nil
}

func writeRIFFChunk(buf *bytes.Buffer, fourCC string, payload []byte) {
	buf.WriteString(fourCC)
	var lenBuf [4]byte
	binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(payload)))
	buf.Write(lenBuf[:])
	buf.Write(payload)
	if len(payload)%2 == 1 {
		buf.WriteByte(0)
	}
}

// validateGIFPreDecode scans GIF87a/GIF89a block headers without decompressing
// pixel buffers so oversized frames and excessive frame counts are rejected
// before gif.DecodeAll allocates memory. It simultaneously strips Comment (0x21 0xFE),
// XMP / non-animation Application (0x21 0xFF), and other non-graphic metadata extensions,
// and truncates any trailing polyglot bytes after the 0x3B trailer.
func validateGIFPreDecode(raw []byte) ([]byte, error) {
	if len(raw) < 13 {
		return nil, model.ErrValidation("invalid or truncated GIF image")
	}
	if string(raw[:6]) != "GIF87a" && string(raw[:6]) != "GIF89a" {
		return nil, model.ErrValidation("invalid GIF header")
	}

	pos := 6
	// Logical Screen Descriptor (7 bytes): width(2), height(2), packed(1), bg(1), aspect(1).
	lsW := int(binary.LittleEndian.Uint16(raw[pos : pos+2]))
	lsH := int(binary.LittleEndian.Uint16(raw[pos+2 : pos+4]))
	packed := raw[pos+4]
	pos += 7
	if lsW <= 0 || lsH <= 0 || lsW > MaxGIFDimension || lsH > MaxGIFDimension || int64(lsW)*int64(lsH) > MaxTotalPixels {
		return nil, model.ErrValidation(
			fmt.Sprintf("GIF dimensions %dx%d exceed maximum %dx%d", lsW, lsH, MaxGIFDimension, MaxGIFDimension),
		)
	}

	// Optional Global Color Table.
	if packed&0x80 != 0 {
		gctSize := 3 * (1 << ((packed & 0x07) + 1))
		if pos+gctSize > len(raw) {
			return nil, model.ErrValidation("truncated GIF global color table")
		}
		pos += gctSize
	}

	var clean bytes.Buffer
	clean.Grow(len(raw))
	clean.Write(raw[:pos])

	skipSubBlocks := func() error {
		for {
			if pos >= len(raw) {
				return model.ErrValidation("truncated GIF data sub-block")
			}
			blockLen := int(raw[pos])
			pos++
			if blockLen == 0 {
				return nil
			}
			if pos+blockLen > len(raw) {
				return model.ErrValidation("truncated GIF data sub-block")
			}
			pos += blockLen
		}
	}

	frames := 0
	var totalPixels int64
	for pos < len(raw) {
		blockStart := pos
		introducer := raw[pos]
		pos++

		switch introducer {
		case 0x3B: // Trailer
			if frames == 0 {
				return nil, model.ErrValidation("GIF image contains no frames")
			}
			clean.WriteByte(0x3B)
			// Truncate any trailing bytes after the GIF trailer.
			return clean.Bytes(), nil

		case 0x21: // Extension block
			if pos >= len(raw) {
				return nil, model.ErrValidation("truncated GIF extension block")
			}
			label := raw[pos]
			pos++ // extension label

			keep := false
			switch label {
			case 0xF9: // Graphic Control Extension (frame delay, disposal, transparency)
				keep = true
			case 0xFE: // Comment Extension — strip metadata
				keep = false
			case 0xFF: // Application Extension — preserve only animation loop extensions, strip XMP/metadata
				if pos < len(raw) && int(raw[pos]) == 11 && pos+12 <= len(raw) {
					appID := string(raw[pos+1 : pos+12])
					if appID == "NETSCAPE2.0" || appID == "ANIMEXTS1.0" {
						keep = true
					}
				}
			default:
				keep = false
			}

			if err := skipSubBlocks(); err != nil {
				return nil, err
			}
			if keep {
				clean.Write(raw[blockStart:pos])
			}

		case 0x2C: // Image Descriptor (one frame)
			frames++
			if frames > MaxGIFFrames {
				return nil, model.ErrValidation(
					fmt.Sprintf("GIF frame count exceeds maximum %d frames", MaxGIFFrames),
				)
			}
			if pos+9 > len(raw) {
				return nil, model.ErrValidation("truncated GIF image descriptor")
			}
			frameW := int(binary.LittleEndian.Uint16(raw[pos+4 : pos+6]))
			frameH := int(binary.LittleEndian.Uint16(raw[pos+6 : pos+8]))
			framePacked := raw[pos+8]
			pos += 9

			if frameW <= 0 || frameH <= 0 || frameW > MaxGIFDimension || frameH > MaxGIFDimension {
				return nil, model.ErrValidation(
					fmt.Sprintf("GIF frame dimensions %dx%d exceed maximum %dx%d", frameW, frameH, MaxGIFDimension, MaxGIFDimension),
				)
			}
			framePixels := int64(frameW) * int64(frameH)
			if framePixels > MaxTotalPixels {
				return nil, model.ErrValidation("GIF frame pixel count exceeds maximum allowed size")
			}
			totalPixels += framePixels
			if totalPixels > MaxTotalPixels {
				return nil, model.ErrValidation(
					fmt.Sprintf("GIF cumulative pixel count %d exceeds maximum %d pixels", totalPixels, MaxTotalPixels),
				)
			}

			// Optional Local Color Table.
			if framePacked&0x80 != 0 {
				lctSize := 3 * (1 << ((framePacked & 0x07) + 1))
				if pos+lctSize > len(raw) {
					return nil, model.ErrValidation("truncated GIF local color table")
				}
				pos += lctSize
			}

			// LZW minimum code size (1 byte) + image data sub-blocks.
			if pos >= len(raw) {
				return nil, model.ErrValidation("truncated GIF image data")
			}
			pos++
			if err := skipSubBlocks(); err != nil {
				return nil, err
			}
			clean.Write(raw[blockStart:pos])

		case 0x00:
			continue

		default:
			return nil, model.ErrValidation("malformed GIF block")
		}
	}

	if frames == 0 {
		return nil, model.ErrValidation("GIF image contains no frames")
	}
	clean.WriteByte(0x3B)
	return clean.Bytes(), nil
}

func writeFileAtomic(dir, destPath string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func isValidMediaRequestPath(p string) bool {
	_, ok := extractSafeFilename(p)
	return ok
}

func extractSafeFilename(urlPath string) (string, bool) {
	name := urlPath
	if strings.HasPrefix(name, "/media/") {
		name = strings.TrimPrefix(name, "/media/")
	} else {
		name = strings.TrimPrefix(name, "/")
	}
	if !validFilenameRe.MatchString(name) {
		return "", false
	}
	return name, true
}
