package controllers

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	texttmpl "text/template"

	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/blkhole-sh/blkhole/internal/store"
	"github.com/go-chi/chi/v5"
	qrcode "github.com/skip2/go-qrcode"
)

//go:embed mobileconfig.tmpl
var mobileconfigTemplateSource string

var mobileconfigTemplate = texttmpl.Must(
	texttmpl.New("mobileconfig").
		Funcs(texttmpl.FuncMap{"xml": xmlEscapeString}).
		Parse(mobileconfigTemplateSource),
)

const qrPageTemplateSource = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>blkhole — {{ .DeviceName }}</title>
<style>
  :root { color-scheme: light; }
  body {
    margin: 0;
    min-height: 100vh;
    display: flex;
    align-items: center;
    justify-content: center;
    background: #ffffff;
    color: #0a0a0a;
    font-family: -apple-system, BlinkMacSystemFont, "Inter", "Helvetica Neue", sans-serif;
    padding: 24px;
    box-sizing: border-box;
  }
  main {
    width: 100%;
    max-width: 360px;
    text-align: center;
  }
  .kicker {
    font-size: 11px;
    letter-spacing: 0.14em;
    text-transform: uppercase;
    color: #737373;
    margin: 0 0 8px;
  }
  h1 {
    font-size: 24px;
    font-weight: 600;
    letter-spacing: -0.02em;
    margin: 0 0 24px;
  }
  .qr {
    display: inline-block;
    padding: 16px;
    border: 1px solid #e5e5e5;
    background: #ffffff;
  }
  .qr svg {
    display: block;
    width: 240px;
    height: 240px;
    shape-rendering: crispEdges;
  }
  .hint {
    margin: 20px 0 12px;
    font-size: 14px;
    color: #525252;
  }
  a.download {
    display: inline-block;
    font-size: 13px;
    color: #0a0a0a;
    text-underline-offset: 3px;
  }
</style>
</head>
<body>
  <main>
    <p class="kicker">DEVICE PROFILE</p>
    <h1>{{ .DeviceName }}</h1>
    <div class="qr">{{ .QRSVG }}</div>
    <p class="hint">Scan with iPhone or iPad to install the DNS profile.</p>
    <a class="download" href="{{ .DownloadPath }}">Download .mobileconfig</a>
  </main>
</body>
</html>
`

var qrPageTemplate = template.Must(template.New("qrpage").Parse(qrPageTemplateSource))

// DeviceDownloadController serves temporary 5-minute RAM-backed Apple
// .mobileconfig downloads and scannable SVG QR pages.
type DeviceDownloadController interface {
	DownloadProfile(w http.ResponseWriter, r *http.Request)
	QRPage(w http.ResponseWriter, r *http.Request)
}

// DeviceDownloadConfig provides domain/URL settings for generated profiles and QR links.
type DeviceDownloadConfig struct {
	BaseURL string
	Domain  string
	Port    string
}

type deviceDownloadController struct {
	store   *store.Store
	ca      services.RootCAService
	baseURL string
	domain  string
	port    string
}

// NewDeviceDownloadController creates a controller for /d/{token} and /d/{token}/qr.
func NewDeviceDownloadController(st *store.Store, ca services.RootCAService, cfg DeviceDownloadConfig) DeviceDownloadController {
	return &deviceDownloadController{
		store:   st,
		ca:      ca,
		baseURL: strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/"),
		domain:  strings.TrimSpace(cfg.Domain),
		port:    strings.TrimSpace(cfg.Port),
	}
}

type mobileconfigData struct {
	DeviceName string
	DeviceHash string
	UUID       string
	DNSUUID    string
	CAUUID     string
	ServerURL  string
	RootCACert string
}

type qrPageData struct {
	DeviceName   string
	DownloadPath string
	QRSVG        template.HTML
}

// DownloadProfile serves an Apple .mobileconfig profile (with embedded Root CA
// when available) for a valid 5-minute RAM download token.
func (c *deviceDownloadController) DownloadProfile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	token := chi.URLParam(r, "token")
	deviceName, deviceHash, ok := c.resolveActiveToken(token)
	if !ok {
		http.Error(w, "download link is invalid or expired", http.StatusNotFound)
		return
	}

	// Apple encrypted DNS profiles declare DNSProtocol=HTTPS and require a
	// real public HTTPS domain (port mode / localhost is local-dev only).
	if !c.hasPublicHTTPSDomain() {
		http.Error(w, "Apple .mobileconfig profiles require standalone HTTPS mode (-d <domain>)", http.StatusBadRequest)
		return
	}

	// Generate distinct RFC 4122 v4 UUIDs for the top-level profile and sub-payloads.
	profileUUID, err := newUUIDv4()
	if err != nil {
		http.Error(w, "failed to generate profile", http.StatusInternalServerError)
		return
	}
	dnsUUID, err := newUUIDv4()
	if err != nil {
		http.Error(w, "failed to generate profile", http.StatusInternalServerError)
		return
	}
	caUUID, err := newUUIDv4()
	if err != nil {
		http.Error(w, "failed to generate profile", http.StatusInternalServerError)
		return
	}

	// Embed the active Root CA as base64-encoded DER when available.
	var rootCABase64 string
	if c.ca != nil {
		if cert := c.ca.RootCertificate(); cert != nil && len(cert.Raw) > 0 {
			rootCABase64 = base64.StdEncoding.EncodeToString(cert.Raw)
		}
	}

	var buf bytes.Buffer
	if err := mobileconfigTemplate.Execute(&buf, mobileconfigData{
		DeviceName: deviceName,
		DeviceHash: deviceHash,
		UUID:       profileUUID,
		DNSUUID:    dnsUUID,
		CAUUID:     caUUID,
		ServerURL:  c.deviceDoHURL(deviceHash),
		RootCACert: rootCABase64,
	}); err != nil {
		http.Error(w, "failed to render profile", http.StatusInternalServerError)
		return
	}

	filename := "blkhole-" + sanitizeFilename(deviceName) + ".mobileconfig"
	w.Header().Set("Content-Type", "application/x-apple-aspen-config")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// QRPage serves a minimal self-contained HTML page with a crisp inline SVG QR
// code pointing to the /d/{token} download URL.
func (c *deviceDownloadController) QRPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	token := chi.URLParam(r, "token")
	deviceName, _, ok := c.resolveActiveToken(token)
	if !ok {
		http.Error(w, "download link is invalid or expired", http.StatusNotFound)
		return
	}

	downloadPath := "/d/" + token
	downloadURL := downloadPath
	if c.baseURL != "" {
		downloadURL = c.baseURL + downloadPath
	}

	svg, err := renderQRSVG(downloadURL)
	if err != nil {
		http.Error(w, "failed to generate QR code", http.StatusInternalServerError)
		return
	}

	var buf bytes.Buffer
	if err := qrPageTemplate.Execute(&buf, qrPageData{
		DeviceName:   deviceName,
		DownloadPath: downloadPath,
		QRSVG:        template.HTML(svg),
	}); err != nil {
		http.Error(w, "failed to render QR page", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// resolveActiveToken validates the RAM download token and verifies that both
// the original account instance and original device hash are still active.
func (c *deviceDownloadController) resolveActiveToken(token string) (deviceName, deviceHash string, ok bool) {
	_, deviceName, deviceHash, ok = c.store.ResolveDownloadToken(token)
	return deviceName, deviceHash, ok
}

// hasPublicHTTPSDomain reports whether the server is configured with a real
// standalone HTTPS domain (not plain HTTP port mode or localhost).
func (c *deviceDownloadController) hasPublicHTTPSDomain() bool {
	if c.port != "" || c.domain == "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSuffix(c.domain, "."), "localhost")
}

// deviceDoHURL builds the per-device DNS-over-HTTPS endpoint URL for .mobileconfig.
func (c *deviceDownloadController) deviceDoHURL(deviceHash string) string {
	return fmt.Sprintf("https://%s.%s/dns-query", deviceHash, strings.TrimSuffix(c.domain, "."))
}

// renderQRSVG encodes content into a crisp monochrome inline SVG QR code using
// a single SVG path element (no external assets or raster scaling).
func renderQRSVG(content string) (string, error) {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return "", err
	}
	bitmap := qr.Bitmap()
	size := len(bitmap)

	var path strings.Builder
	for y, row := range bitmap {
		for x, dark := range row {
			if dark {
				fmt.Fprintf(&path, "M%d %dh1v1h-1z", x, y)
			}
		}
	}

	return fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" role="img" aria-label="Device setup QR code"><rect width="%d" height="%d" fill="#ffffff"/><path d="%s" fill="#000000"/></svg>`,
		size, size, size, size, path.String(),
	), nil
}

// xmlEscapeString escapes XML special characters for safe interpolation inside plist XML.
func xmlEscapeString(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// sanitizeFilename restricts a device name to safe filename characters for Content-Disposition.
func sanitizeFilename(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-")
	if out == "" {
		return "device"
	}
	return out
}

// newUUIDv4 generates a random uppercase RFC 4122 version 4 UUID string.
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08X-%04X-%04X-%04X-%012X",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
