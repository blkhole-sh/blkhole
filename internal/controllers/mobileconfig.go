package controllers

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"text/template"

	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
)

//go:embed mobileconfig.tmpl
var mobileConfigTemplateContent string

// generateUUID creates a UUID v4 using standard library
func generateUUID() (string, error) {
	bytes := make([]byte, 16)
	if _, err := rand.Read(bytes); err != nil {
		return "", err
	}

	// Set version (4) and variant bits
	bytes[6] = (bytes[6] & 0x0f) | 0x40 // Version 4
	bytes[8] = (bytes[8] & 0x3f) | 0x80 // Variant bits

	return fmt.Sprintf("%x-%x-%x-%x-%x",
		bytes[0:4], bytes[4:6], bytes[6:8], bytes[8:10], bytes[10:16]), nil
}

func xmlText(value string) (string, error) {
	var text strings.Builder
	err := xml.EscapeText(&text, []byte(value))
	return text.String(), err
}

var mobileConfigTemplate = template.Must(template.New("mobileconfig").Funcs(template.FuncMap{"xml": xmlText}).Parse(mobileConfigTemplateContent))

// MobileConfigController defines the interface for mobile config operations
type MobileConfigController interface {
	GenerateConfig(http.ResponseWriter, *http.Request)
}

// mobileConfigController implements the MobileConfigController interface
type mobileConfigController struct {
	domain      string
	devices     repos.DeviceRepo
	authService services.AuthService
	ca          services.RootCAService
}

// NewMobileConfigController creates a new MobileConfigController instance
func NewMobileConfigController(domain string, devices repos.DeviceRepo, authService services.AuthService, ca services.RootCAService) MobileConfigController {
	return &mobileConfigController{
		domain:      domain,
		devices:     devices,
		authService: authService,
		ca:          ca,
	}
}

func (mc *mobileConfigController) GenerateConfig(w http.ResponseWriter, r *http.Request) {
	// Get device id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	// Get current user from context
	user, err := mc.authService.UserFromContext(r.Context())
	if err != nil {
		log.Printf("failed to get user from context: %v", err)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Find device with given id in db
	device, err := mc.devices.FindByID(id)
	if err != nil {
		log.Printf("failed to find device by id %d: %v", id, err)
		http.Error(w, "Unable to find device in db", http.StatusNotFound)
		return
	}

	// Verify device belongs to user
	if device.UserID != user.ID {
		log.Printf("user %d attempted to access device %d owned by %d", user.ID, device.ID, device.UserID)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Generate UUIDs for mobile config
	uuid1, err := generateUUID()
	if err != nil {
		log.Printf("failed to generate uuid: %v", err)
		http.Error(w, "Unable to generate uuid", http.StatusInternalServerError)
		return
	}

	uuid2, err := generateUUID()
	if err != nil {
		log.Printf("failed to generate uuid: %v", err)
		http.Error(w, "Unable to generate uuid", http.StatusInternalServerError)
		return
	}

	var rootCACert, caUUID string
	if mc.ca != nil {
		if cert := mc.ca.RootCertificate(); cert != nil && len(cert.Raw) > 0 {
			caUUID, err = generateUUID()
			if err != nil {
				log.Printf("failed to generate uuid: %v", err)
				http.Error(w, "Unable to generate uuid", http.StatusInternalServerError)
				return
			}
			rootCACert = base64.StdEncoding.EncodeToString(cert.Raw)
		}
	}

	// Build server URL using device hash (required for DNS query endpoint)
	serverURL := "https://" + device.SetupHostname(mc.domain) + "/dns-query"

	// Prepare template data
	data := struct {
		DeviceHash string
		DeviceName string
		UUID       string
		DNSUUID    string
		CAUUID     string
		RootCACert string
		ServerURL  string
	}{
		DeviceHash: device.Hash,
		DeviceName: device.Name,
		UUID:       uuid1,
		DNSUUID:    uuid2,
		CAUUID:     caUUID,
		RootCACert: rootCACert,
		ServerURL:  serverURL,
	}

	// Render before writing headers so template errors return a clean 500
	var buf bytes.Buffer
	if err := mobileConfigTemplate.Execute(&buf, data); err != nil {
		log.Printf("failed to execute mobile config template: %v", err)
		http.Error(w, "Unable to generate mobile config", http.StatusInternalServerError)
		return
	}

	// Set response headers
	w.Header().Set("Content-Type", "application/x-apple-aspen-config")
	w.Header().Set("Content-Disposition", `attachment; filename="blkhole.mobileconfig"`)
	_, _ = w.Write(buf.Bytes())
}
