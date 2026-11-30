package controllers

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
)

type factorRequest struct {
	Password string `json:"password"`
	Code     string `json:"code"`
}

func (c *authController) readFactorRequest(w http.ResponseWriter, r *http.Request) (*model.User, factorRequest, bool) {
	w.Header().Set("Cache-Control", "no-store")
	var input factorRequest
	u, ok := currentUser(w, r, c.authService)
	if !ok {
		return nil, input, false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&input); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return nil, input, false
	}
	return u, input, true
}

func writeFactorError(w http.ResponseWriter, err error, badCredentials int) {
	switch {
	case errors.Is(err, repos.ErrFactorLimited):
		http.Error(w, "Too many attempts. Try again later.", http.StatusTooManyRequests)
	case errors.Is(err, repos.ErrFactorState) && badCredentials != http.StatusUnauthorized:
		http.Error(w, "Setup expired or two-factor state changed", http.StatusConflict)
	case errors.Is(err, services.ErrInvalidCredentials), errors.Is(err, repos.ErrFactorInvalid), errors.Is(err, repos.ErrFactorState):
		http.Error(w, "Invalid credentials", badCredentials)
	default:
		http.Error(w, "Unable to complete authentication", http.StatusInternalServerError)
	}
}

func (c *authController) StartTwoFactor(w http.ResponseWriter, r *http.Request) {
	u, req, ok := c.readFactorRequest(w, r)
	if !ok {
		return
	}
	setup, err := c.authService.StartTwoFactor(u, req.Password)
	if err != nil {
		writeFactorError(w, err, http.StatusForbidden)
		return
	}
	json.NewEncoder(w).Encode(setup)
}

func (c *authController) ConfirmTwoFactor(w http.ResponseWriter, r *http.Request) {
	u, req, ok := c.readFactorRequest(w, r)
	if !ok {
		return
	}
	codes, err := c.authService.ConfirmTwoFactor(u, req.Code)
	if err != nil {
		writeFactorError(w, err, http.StatusForbidden)
		return
	}
	clearAuthCookies(w, c.secureCookies)
	json.NewEncoder(w).Encode(map[string][]string{"recoveryCodes": codes})
}

func (c *authController) DisableTwoFactor(w http.ResponseWriter, r *http.Request) {
	u, req, ok := c.readFactorRequest(w, r)
	if !ok {
		return
	}
	if err := c.authService.DisableTwoFactor(u, req.Password, req.Code); err != nil {
		writeFactorError(w, err, http.StatusForbidden)
		return
	}
	clearAuthCookies(w, c.secureCookies)
	w.WriteHeader(http.StatusNoContent)
}
