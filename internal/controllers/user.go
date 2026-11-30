// Package controllers provides HTTP request handlers for the blkhole DNS blocker API.
package controllers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"

	"github.com/go-chi/chi/v5"
)

// UserController defines the interface for user operations
type UserController interface {
	FindByID(http.ResponseWriter, *http.Request)
	Update(http.ResponseWriter, *http.Request)
	Delete(http.ResponseWriter, *http.Request)
}

// userController implements the UserController interface
type userController struct {
	contentBlocker services.ContentBlocker
	users          repos.UserRepo
	authService    services.AuthService
	cryptoService  services.CryptoService
	secureCookies  bool
}

// NewUserController creates a new UserController instance
func NewUserController(userRepo repos.UserRepo, contentBlocker services.ContentBlocker, authService services.AuthService, cryptoService services.CryptoService, secureCookies bool) UserController {
	return &userController{
		contentBlocker: contentBlocker,
		users:          userRepo,
		authService:    authService,
		cryptoService:  cryptoService,
		secureCookies:  secureCookies,
	}
}

func (uc *userController) FindByID(w http.ResponseWriter, r *http.Request) {
	// Get current user
	currentUser, err := uc.authService.UserFromContext(r.Context())
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	if currentUser.ID != id {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	u, err := uc.users.FindByID(id)
	if err != nil {
		log.Printf("unable to find user in db: %v", err)
		http.Error(w, "Unable to find user in db", http.StatusNotFound)
		return
	}

	// Respond with JSON encoded user
	json.NewEncoder(w).Encode(u.ToDTO())
}

func (uc *userController) Update(w http.ResponseWriter, r *http.Request) {
	// Get current user
	currentUser, err := uc.authService.UserFromContext(r.Context())
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	if currentUser.ID != id {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Decode request body — supports optional password change fields
	var req struct {
		Name            string  `json:"name"`
		Email           *string `json:"email"`
		Timezone        *string `json:"timezone"`
		CurrentPassword string  `json:"currentPassword"`
		NewPassword     string  `json:"newPassword"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Printf("unable to decode user from request body: %v", err)
		http.Error(w, "Unable to decode user from request body", http.StatusBadRequest)
		return
	}

	u := model.User{ID: id, Name: currentUser.Name, Email: currentUser.Email, TwoFactorEnabled: currentUser.TwoFactorEnabled}
	if req.Name != "" {
		u.Name = req.Name
	}
	if req.Email != nil {
		u.Email = repos.NormalizeEmail(*req.Email)
		if !validEmail(u.Email) {
			http.Error(w, "Invalid email", http.StatusBadRequest)
			return
		}
	}

	timezoneChanged := req.Timezone != nil && *req.Timezone != currentUser.Timezone
	if req.Timezone != nil && *req.Timezone == "" {
		http.Error(w, model.ErrInvalidTimezone.Error(), http.StatusBadRequest)
		return
	}
	if timezoneChanged {
		u.Timezone = *req.Timezone
	}

	// If a password change is requested, verify current password first
	if req.CurrentPassword != "" || req.NewPassword != "" {
		if req.CurrentPassword == "" || req.NewPassword == "" {
			http.Error(w, "Both currentPassword and newPassword are required", http.StatusBadRequest)
			return
		}

		valid, err := uc.cryptoService.VerifyPassword(req.CurrentPassword, currentUser.PasswordHash)
		if err != nil || !valid {
			http.Error(w, "Current password is incorrect", http.StatusBadRequest)
			return
		}

		if err := validateNewPassword(req.NewPassword); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		newHash, err := uc.cryptoService.HashPassword(req.NewPassword)
		if err != nil {
			log.Printf("failed to hash new password for user %d: %v", id, err)
			http.Error(w, "Unable to update password", http.StatusInternalServerError)
			return
		}

		u.PasswordHash = newHash
	}

	// Update user in db
	if err := uc.users.Update(id, &u); err != nil {
		if errors.Is(err, model.ErrInvalidTimezone) {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if errors.Is(err, repos.ErrEmailTaken) {
			http.Error(w, "Email already registered", http.StatusConflict)
			return
		}
		log.Printf("failed to update user with id %d: %v", id, err)
		http.Error(w, "Unable to update user", http.StatusInternalServerError)
		return
	}

	// Load relations for the DTO
	if err := uc.users.LoadRelations(&u); err != nil {
		log.Printf("failed to load relations for user %d: %v", id, err)
	}

	dto := u.ToDTO()
	if timezoneChanged {
		if err := uc.contentBlocker.Reload(); err != nil {
			log.Printf("timezone saved for user %d but DNS refresh failed: %v", id, err)
			if errors.Is(err, services.ErrDNSReloadPending) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				json.NewEncoder(w).Encode(struct {
					model.UserDTO
					Message string `json:"message"`
				}{dto, "Timezone saved; DNS refresh pending. The server will retry automatically."})
			} else {
				http.Error(w, "Timezone saved but DNS refresh unavailable", http.StatusServiceUnavailable)
			}
			return
		}
	}
	json.NewEncoder(w).Encode(dto)
}

func (uc *userController) Delete(w http.ResponseWriter, r *http.Request) {
	// Get current user
	currentUser, err := uc.authService.UserFromContext(r.Context())
	if err != nil {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}

	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	if currentUser.ID != id {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Delete user from db
	if err := uc.users.Delete(id); err != nil {
		log.Printf("failed to delete user with id %d: %v", id, err)
		http.Error(w, "Unable to delete user", http.StatusInternalServerError)
		return
	}

	clearAuthCookies(w, uc.secureCookies)
	if err := uc.contentBlocker.Reload(); err != nil {
		if errors.Is(err, services.ErrDNSReloadPending) {
			writeDNSPending(w, err, nil)
		} else {
			log.Printf("account deleted but DNS refresh unavailable: %v", err)
			http.Error(w, "Account deleted but DNS refresh unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
