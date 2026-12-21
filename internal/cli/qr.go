package cli

import (
	"strings"

	qrcode "github.com/skip2/go-qrcode"
)

// RenderTerminalQR encodes content as a compact UTF-8 half-block QR code
// (2 vertical modules per line) suitable for scanning directly from a terminal.
func RenderTerminalQR(content string) (string, error) {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", err
	}

	// go-qrcode's Bitmap() already includes the standard 4-module quiet zone border.
	grid := qr.Bitmap()
	height := len(grid)
	if height == 0 {
		return "", nil
	}

	// Render two module rows per text line using Unicode half-blocks so aspect ratio stays square.
	// Dark modules use the terminal foreground ("█"/"▀"/"▄") on light/dark themes cleanly when
	// inverted (bright quiet zone around dark data modules), which works reliably on dark terminals.
	var sb strings.Builder
	for y := 0; y < height; y += 2 {
		topRow := grid[y]
		var botRow []bool
		if y+1 < height {
			botRow = grid[y+1]
		}
		for x := range topRow {
			// Invert polarity so white background modules are rendered with filled blocks on dark terminals.
			topLight := !topRow[x]
			botLight := true
			if botRow != nil {
				botLight = !botRow[x]
			}

			switch {
			case topLight && botLight:
				sb.WriteRune('█')
			case topLight && !botLight:
				sb.WriteRune('▀')
			case !topLight && botLight:
				sb.WriteRune('▄')
			default:
				sb.WriteRune(' ')
			}
		}
		sb.WriteByte('\n')
	}
	return sb.String(), nil
}
