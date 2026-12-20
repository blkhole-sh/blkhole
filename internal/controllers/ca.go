package controllers

import (
	"encoding/pem"
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/services"
)

// CAController serves the active private Root CA certificate for client installation.
type CAController interface {
	DownloadCert(w http.ResponseWriter, r *http.Request)
}

type caController struct {
	ca services.RootCAService
}

// NewCAController creates a new CAController instance.
func NewCAController(ca services.RootCAService) CAController {
	return &caController{ca: ca}
}

func (c *caController) DownloadCert(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if c.ca == nil {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Root CA is not available", http.StatusServiceUnavailable)
		return
	}
	cert := c.ca.RootCertificate()
	if cert == nil || len(cert.Raw) == 0 {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "Root CA is not available", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="blkhole-root-ca.cer"`)
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}

	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: cert.Raw,
	})
	_, _ = w.Write(certPEM)
}
