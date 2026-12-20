package controllers

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
)

// Mock DeviceRepo
type mockDeviceRepo struct {
	devices map[int]*model.Device
}

func (m *mockDeviceRepo) FindByID(id int) (*model.Device, error) {
	if d, ok := m.devices[id]; ok {
		return d, nil
	}
	return nil, errors.New("device not found")
}

func (m *mockDeviceRepo) Create(d *model.Device) error              { return nil }
func (m *mockDeviceRepo) Update(id int, d *model.Device) error      { return nil }
func (m *mockDeviceRepo) Delete(id int) error                       { return nil }
func (m *mockDeviceRepo) LinkSchedule(id int, scheduleID int) error { return nil }
func (m *mockDeviceRepo) FindByHash(hash string) (*model.Device, error) {
	for _, d := range m.devices {
		if d.Hash == hash {
			return d, nil
		}
	}
	return nil, errors.New("device not found")
}
func (m *mockDeviceRepo) FindByUser(userID int) ([]*model.Device, error)         { return nil, nil }
func (m *mockDeviceRepo) FindBySchedule(scheduleID int) ([]*model.Device, error) { return nil, nil }
func (m *mockDeviceRepo) FindAllRows() ([]*model.Device, error)                  { return nil, nil }
func (m *mockDeviceRepo) FindDeviceSchedule() ([]*model.DeviceSchedule, error)   { return nil, nil }

// Mock AuthService
type mockAuthService struct {
	services.AuthService
	currentUser *model.User
	err         error
}

func (m *mockAuthService) UserFromContext(ctx context.Context) (*model.User, error) {
	if m.err != nil {
		return nil, m.err
	}
	return m.currentUser, nil
}

type plistElement struct {
	XMLName  xml.Name
	Text     string         `xml:",chardata"`
	Children []plistElement `xml:",any"`
}

func (e plistElement) value(t *testing.T, key string) plistElement {
	t.Helper()
	if e.XMLName.Local != "dict" {
		t.Fatalf("expected dict containing %q, got %s", key, e.XMLName.Local)
	}
	for i := 0; i+1 < len(e.Children); i += 2 {
		if k := e.Children[i]; k.XMLName.Local == "key" && k.Text == key {
			return e.Children[i+1]
		}
	}
	t.Fatalf("missing plist key %q", key)
	return plistElement{}
}

func TestGenerateConfig(t *testing.T) {
	const deviceName = `Sam's "Phone" & <Work>`
	// Setup
	deviceRepo := &mockDeviceRepo{
		devices: map[int]*model.Device{
			1: {ID: 1, UserID: 100, Name: deviceName, Hash: "hash1"},
			2: {ID: 2, UserID: 200, Name: "Other's Device", Hash: "hash2"},
		},
	}
	ca, err := services.NewRootCAService(filepath.Join(t.TempDir(), "ca"))
	if err != nil {
		t.Fatalf("NewRootCAService failed: %v", err)
	}

	tests := []struct {
		name           string
		deviceID       string
		currentUser    *model.User
		authErr        error
		expectedStatus int
	}{
		{
			name:           "Authorized Access",
			deviceID:       "1",
			currentUser:    &model.User{ID: 100},
			expectedStatus: http.StatusOK,
		},
		{
			name:           "Unauthorized Access (Wrong User)",
			deviceID:       "1",
			currentUser:    &model.User{ID: 200},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "Unauthorized Access (Device belongs to another)",
			deviceID:       "2",
			currentUser:    &model.User{ID: 100},
			expectedStatus: http.StatusForbidden,
		},
		{
			name:           "Device Not Found",
			deviceID:       "999",
			currentUser:    &model.User{ID: 100},
			expectedStatus: http.StatusNotFound,
		},
		{
			name:           "User Not Authenticated",
			deviceID:       "1",
			currentUser:    nil,
			authErr:        errors.New("no token"),
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name:           "Invalid Device ID",
			deviceID:       "abc",
			currentUser:    &model.User{ID: 100},
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			authService := &mockAuthService{
				currentUser: tt.currentUser,
				err:         tt.authErr,
			}
			controller := NewMobileConfigController("example.com", deviceRepo, authService, ca)

			req := httptest.NewRequest("GET", "https://alias.invalid/devices/"+tt.deviceID+"/config", nil)

			// Setup chi context
			rctx := chi.NewRouteContext()
			rctx.URLParams.Add("id", tt.deviceID)
			req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

			w := httptest.NewRecorder()
			controller.GenerateConfig(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if tt.expectedStatus == http.StatusOK {
				// Verify response headers
				if w.Header().Get("Content-Type") != "application/x-apple-aspen-config" {
					t.Errorf("expected Content-Type application/x-apple-aspen-config, got %s", w.Header().Get("Content-Type"))
				}
				if w.Header().Get("Content-Disposition") != `attachment; filename="blkhole.mobileconfig"` {
					t.Errorf("expected Content-Disposition attachment, got %s", w.Header().Get("Content-Disposition"))
				}

				if !strings.Contains(w.Body.String(), "<!DOCTYPE plist PUBLIC") {
					t.Error("missing plist doctype")
				}
				var profile struct {
					XMLName xml.Name     `xml:"plist"`
					Dict    plistElement `xml:"dict"`
				}
				if err := xml.Unmarshal(w.Body.Bytes(), &profile); err != nil {
					t.Fatalf("invalid profile XML: %v", err)
				}
				if display := profile.Dict.value(t, "PayloadDisplayName"); display.XMLName.Local != "string" || display.Text != "blkhole for "+deviceName {
					t.Errorf("unexpected display name: %q", display.Text)
				}
				content := profile.Dict.value(t, "PayloadContent")
				if content.XMLName.Local != "array" || len(content.Children) != 2 {
					t.Fatalf("expected 2 payloads in PayloadContent, got %+v", content)
				}

				// Payload 0: DNS over HTTPS
				dnsPayload := content.Children[0]
				if typ := dnsPayload.value(t, "PayloadType"); typ.XMLName.Local != "string" || typ.Text != "com.apple.dnsSettings.managed" {
					t.Errorf("unexpected DNS PayloadType: %q", typ.Text)
				}
				if ident := dnsPayload.value(t, "PayloadIdentifier"); ident.XMLName.Local != "string" || ident.Text != "sh.blkhole.hash1.settings" {
					t.Errorf("unexpected DNS PayloadIdentifier: %q", ident.Text)
				}
				settings := dnsPayload.value(t, "DNSSettings")
				if url := settings.value(t, "ServerURL"); url.XMLName.Local != "string" || url.Text != "https://hash1.example.com/dns-query" {
					t.Errorf("unexpected DNS ServerURL: %q", url.Text)
				}

				// Payload 1: Root CA certificate
				caPayload := content.Children[1]
				if typ := caPayload.value(t, "PayloadType"); typ.XMLName.Local != "string" || typ.Text != "com.apple.security.root" {
					t.Errorf("unexpected CA PayloadType: %q", typ.Text)
				}
				if ident := caPayload.value(t, "PayloadIdentifier"); ident.XMLName.Local != "string" || ident.Text != "sh.blkhole.hash1.ca" {
					t.Errorf("unexpected CA PayloadIdentifier: %q", ident.Text)
				}
				if file := caPayload.value(t, "PayloadCertificateFileName"); file.XMLName.Local != "string" || file.Text != "blkhole-root-ca.cer" {
					t.Errorf("unexpected CA PayloadCertificateFileName: %q", file.Text)
				}
				certData := caPayload.value(t, "PayloadContent")
				if certData.XMLName.Local != "data" {
					t.Fatalf("expected <data> element for CA PayloadContent, got <%s>", certData.XMLName.Local)
				}
				certDER, err := base64.StdEncoding.DecodeString(strings.TrimSpace(certData.Text))
				if err != nil {
					t.Fatalf("failed to decode base64 CA PayloadContent: %v", err)
				}
				parsedCert, err := x509.ParseCertificate(certDER)
				if err != nil {
					t.Fatalf("embedded CA certificate is not valid X.509 DER: %v", err)
				}
				if !parsedCert.IsCA || !bytes.Equal(parsedCert.Raw, ca.RootCertificate().Raw) {
					t.Errorf("embedded CA certificate does not match active Root CA")
				}

				// Verify all 3 payload UUIDs are valid v4 and strictly distinct
				uuidRegex := regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
				uuids := []string{
					profile.Dict.value(t, "PayloadUUID").Text,
					dnsPayload.value(t, "PayloadUUID").Text,
					caPayload.value(t, "PayloadUUID").Text,
				}
				seen := make(map[string]bool, len(uuids))
				for _, u := range uuids {
					if !uuidRegex.MatchString(u) {
						t.Errorf("invalid UUID v4 %q", u)
					}
					if seen[u] {
						t.Errorf("duplicate PayloadUUID %q", u)
					}
					seen[u] = true
				}
			}
		})
	}
}

func TestGenerateConfigWithoutRootCA(t *testing.T) {
	deviceRepo := &mockDeviceRepo{
		devices: map[int]*model.Device{
			1: {ID: 1, UserID: 100, Name: "iPhone", Hash: "hash1"},
		},
	}
	authService := &mockAuthService{currentUser: &model.User{ID: 100}}
	controller := NewMobileConfigController("example.com", deviceRepo, authService, nil)

	req := httptest.NewRequest(http.MethodGet, "/devices/1/config", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("id", "1")
	req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))

	w := httptest.NewRecorder()
	controller.GenerateConfig(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusOK)
	}
	var profile struct {
		XMLName xml.Name     `xml:"plist"`
		Dict    plistElement `xml:"dict"`
	}
	if err := xml.Unmarshal(w.Body.Bytes(), &profile); err != nil {
		t.Fatalf("invalid profile XML: %v", err)
	}
	content := profile.Dict.value(t, "PayloadContent")
	if content.XMLName.Local != "array" || len(content.Children) != 1 {
		t.Fatalf("expected 1 payload without Root CA, got %d", len(content.Children))
	}
	if typ := content.Children[0].value(t, "PayloadType"); typ.Text != "com.apple.dnsSettings.managed" {
		t.Errorf("unexpected PayloadType: %q", typ.Text)
	}
}

func TestGenerateUUID(t *testing.T) {
	// regex for UUID v4
	uuidRegex := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

	uuid, err := generateUUID()
	if err != nil {
		t.Fatalf("generateUUID() returned error: %v", err)
	}

	if !uuidRegex.MatchString(uuid) {
		t.Errorf("generateUUID() returned invalid UUID format: %s", uuid)
	}
}
