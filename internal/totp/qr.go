package totp

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

const (
	// DefaultQRSize is the default rendered QR code dimension in pixels.
	DefaultQRSize = 256

	minQRSize = 64
	maxQRSize = 1024
)

// ErrEmptyQRContent is returned when QR generation is requested for an empty payload.
var ErrEmptyQRContent = errors.New("qr code content must not be empty")

// QRCodePNG renders content as an offline PNG QR code image using pure Go with
// zero external network requests. If size <= 0, DefaultQRSize (256) is used.
func QRCodePNG(content string, size int) ([]byte, error) {
	if strings.TrimSpace(content) == "" {
		return nil, ErrEmptyQRContent
	}
	size = clampQRSize(size)
	png, err := qrcode.Encode(content, qrcode.Medium, size)
	if err != nil {
		return nil, fmt.Errorf("encode qr png: %w", err)
	}
	return png, nil
}

// QRCodeDataURI renders content as a self-contained "data:image/png;base64,..."
// URI suitable for direct use in <img src="..."> with zero external QR services.
func QRCodeDataURI(content string, size int) (string, error) {
	png, err := QRCodePNG(content, size)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(png), nil
}

// QRCodeSVG renders content as a crisp, self-contained inline SVG QR code with
// zero external dependencies or network requests. Horizontal runs of dark
// modules are merged into compact SVG path commands.
func QRCodeSVG(content string, size int) (string, error) {
	if strings.TrimSpace(content) == "" {
		return "", ErrEmptyQRContent
	}
	size = clampQRSize(size)

	q, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", fmt.Errorf("encode qr svg: %w", err)
	}

	bitmap := q.Bitmap()
	dim := len(bitmap)
	if dim == 0 {
		return "", errors.New("qr bitmap is empty")
	}

	var path strings.Builder
	path.Grow(dim * dim / 2)

	for y, row := range bitmap {
		x := 0
		for x < len(row) {
			if !row[x] {
				x++
				continue
			}
			runStart := x
			for x < len(row) && row[x] {
				x++
			}
			runLen := x - runStart
			fmt.Fprintf(&path, "M%d %dh%dv1h-%dz", runStart, y, runLen, runLen)
		}
	}

	var svg strings.Builder
	svg.Grow(path.Len() + 256)
	fmt.Fprintf(
		&svg,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-label="TOTP QR code" shape-rendering="crispEdges"><rect width="100%%" height="100%%" fill="#ffffff"/><path fill="#000000" d="%s"/></svg>`,
		dim, dim, size, size, path.String(),
	)

	return svg.String(), nil
}

// QRCodeSVGDataURI renders content as a "data:image/svg+xml;base64,..." URI
// directly offline.
func QRCodeSVGDataURI(content string, size int) (string, error) {
	svg, err := QRCodeSVG(content, size)
	if err != nil {
		return "", err
	}
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg)), nil
}

func clampQRSize(size int) int {
	if size <= 0 {
		return DefaultQRSize
	}
	if size < minQRSize {
		return minQRSize
	}
	if size > maxQRSize {
		return maxQRSize
	}
	return size
}
