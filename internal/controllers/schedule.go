package controllers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"

	"github.com/go-chi/chi/v5"
)

// ScheduleController defines the interface for schedule operations
type ScheduleController interface {
	IsBlocked(http.ResponseWriter, *http.Request)
	Create(http.ResponseWriter, *http.Request)
	FindByID(http.ResponseWriter, *http.Request)
	FindByUser(http.ResponseWriter, *http.Request)
	Update(http.ResponseWriter, *http.Request)
	Delete(http.ResponseWriter, *http.Request)
}

// scheduleController implements the ScheduleController interface
type scheduleController struct {
	schedules      repos.ScheduleRepo
	devices        repos.DeviceRepo
	lists          repos.ListRepo
	contentBlocker services.ContentBlocker
	authService    services.AuthService
}

// NewScheduleController creates a new ScheduleController instance
func NewScheduleController(scheduleRepo repos.ScheduleRepo, deviceRepo repos.DeviceRepo, listRepo repos.ListRepo, contentBlocker services.ContentBlocker, authService services.AuthService) ScheduleController {
	return &scheduleController{
		contentBlocker: contentBlocker,
		schedules:      scheduleRepo,
		devices:        deviceRepo,
		lists:          listRepo,
		authService:    authService,
	}
}

// requireSchedule loads the schedule with the given id and verifies it belongs
// to the authenticated user. On failure it writes an error response and returns false.
func (sc *scheduleController) requireSchedule(w http.ResponseWriter, r *http.Request, id int) (*model.Schedule, bool) {
	user, ok := currentUser(w, r, sc.authService)
	if !ok {
		return nil, false
	}

	s, err := sc.schedules.FindByID(id)
	if err != nil {
		log.Printf("unable to find schedule in db: %v", err)
		http.Error(w, "Unable to find schedule in db", http.StatusNotFound)
		return nil, false
	}

	if s.UserID != user.ID {
		log.Printf("user %d attempted to access schedule %d owned by %d", user.ID, s.ID, s.UserID)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return nil, false
	}

	return s, true
}

// IsBlocked handles GET requests to check if a domain is blocked
func (sc *scheduleController) IsBlocked(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(w, r, sc.authService)
	if !ok {
		return
	}

	domain := r.URL.Query().Get("domain")
	deviceHash := r.URL.Query().Get("deviceHash")

	device, err := sc.devices.FindByHash(deviceHash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("failed to look up device: %v", err)
		http.Error(w, "Unable to look up device", http.StatusInternalServerError)
		return
	}
	if err != nil || device.UserID != user.ID {
		http.Error(w, "Device not found", http.StatusNotFound)
		return
	}

	// Check if the domain is blocked
	blocked, err := sc.contentBlocker.IsBlocked(domain, deviceHash)
	if err != nil {
		http.Error(w, "Invalid domain", http.StatusBadRequest)
		return
	}

	// Return JSON result
	json.NewEncoder(w).Encode(map[string]bool{"blocked": blocked})
}

var scheduleTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][05]$`)

func uniqueIDs(ids []int) []int {
	seen := make(map[int]bool, len(ids))
	unique := ids[:0]
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}
	return unique
}

func validateSchedule(s *model.Schedule) error {
	if strings.TrimSpace(s.Name) == "" {
		return errors.New("Schedule name is required")
	}
	if !scheduleTime.MatchString(s.StartTime) || !scheduleTime.MatchString(s.EndTime) {
		return errors.New("Schedule times must use HH:MM in 5-minute increments")
	}
	if !(s.Monday || s.Tuesday || s.Wednesday || s.Thursday || s.Friday || s.Saturday || s.Sunday) {
		return errors.New("Select at least one day")
	}
	s.DeviceIDs = uniqueIDs(s.DeviceIDs)
	s.ListIDs = uniqueIDs(s.ListIDs)
	return nil
}

func (sc *scheduleController) Create(w http.ResponseWriter, r *http.Request) {
	// Initialize schedule
	var s model.Schedule

	// Encode schedule from request body
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		log.Printf("unable to decode schedule from request body: %v", err)
		http.Error(w, "Unable to decode schedule from request body", http.StatusBadRequest)
		return
	}

	// Always create the schedule for the authenticated user
	user, ok := currentUser(w, r, sc.authService)
	if !ok {
		return
	}
	s.UserID = user.ID
	s.IsDefault = false
	if err := validateSchedule(&s); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Store schedule into db
	if _, err := sc.schedules.Create(&s); err != nil {
		log.Printf("failed to create schedule: %v", err)
		if errors.Is(err, repos.ErrInvalidScheduleRelation) {
			http.Error(w, "Invalid device or list selection", http.StatusBadRequest)
			return
		}
		http.Error(w, "Unable to create schedule", http.StatusInternalServerError)
		return
	}

	if !reloadBlocker(w, sc.contentBlocker) {
		return
	}

	if err := sc.schedules.LoadRelations(&s); err != nil {
		log.Printf("failed to load relations for schedule %d: %v", s.ID, err)
		http.Error(w, "Unable to load schedule relations", http.StatusInternalServerError)
		return
	}

	// Respond with JSON encoded schedule DTO
	json.NewEncoder(w).Encode(s.ToDTO())
}

func (sc *scheduleController) FindByID(w http.ResponseWriter, r *http.Request) {
	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	// Find schedule in db and verify ownership
	s, ok := sc.requireSchedule(w, r, id)
	if !ok {
		return
	}

	// Respond with JSON encoded schedule DTO
	json.NewEncoder(w).Encode(s.ToDTO())
}

func (sc *scheduleController) FindByUser(w http.ResponseWriter, r *http.Request) {
	// Get user ID from url params
	userID, err := strconv.Atoi(chi.URLParam(r, "userId"))
	if err != nil {
		log.Printf("unable to parse userId from path parameter: %v", err)
		http.Error(w, "Unable to parse userId from path parameter", http.StatusBadRequest)
		return
	}

	// Users may only list their own schedules
	user, ok := currentUser(w, r, sc.authService)
	if !ok {
		return
	}
	if userID != user.ID {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Find schedules in db
	s, err := sc.schedules.FindByUser(userID)
	if err != nil {
		log.Printf("unable to find schedules in db: %v", err)
		http.Error(w, "Unable to find schedules in db", http.StatusNotFound)
		return
	}

	if r.URL.Query().Get("effective") == "true" {
		now := time.Now()
		s = slices.DeleteFunc(s, func(schedule *model.Schedule) bool { return !cache.ScheduleActiveAt(schedule, now) })
	}

	// Convert to DTOs with device and list names
	scheduleDTOs := make([]model.ScheduleDTO, len(s))
	for i, schedule := range s {
		scheduleDTOs[i] = schedule.ToDTO()
	}

	// Respond with JSON encoded schedule DTOs
	json.NewEncoder(w).Encode(scheduleDTOs)
}

func (sc *scheduleController) Update(w http.ResponseWriter, r *http.Request) {
	// Initialize schedule
	var s model.Schedule

	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	// Encode schedule from request body
	if err := json.NewDecoder(r.Body).Decode(&s); err != nil {
		log.Printf("unable to decode schedule from request body: %v", err)
		http.Error(w, "Unable to decode schedule from request body", http.StatusBadRequest)
		return
	}

	existing, ok := sc.requireSchedule(w, r, id)
	if !ok {
		return
	}
	if existing.IsDefault && (s.Name != existing.Name || !s.Active || s.StartTime != "00:00" || s.EndTime != "00:00" ||
		!(s.Monday && s.Tuesday && s.Wednesday && s.Thursday && s.Friday && s.Saturday && s.Sunday)) {
		http.Error(w, "Only device and list assignments can change on default schedules", http.StatusForbidden)
		return
	}
	if err := validateSchedule(&s); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// Update schedule in db
	if err := sc.schedules.Update(id, &s); err != nil {
		log.Printf("failed to update schedule with id %d: %v", id, err)
		if errors.Is(err, repos.ErrInvalidScheduleRelation) {
			http.Error(w, "Invalid device or list selection", http.StatusBadRequest)
			return
		}
		http.Error(w, "Unable to update schedule", http.StatusInternalServerError)
		return
	}

	if !reloadBlocker(w, sc.contentBlocker) {
		return
	}

	// Fetch the updated schedule from database
	updatedSchedule, err := sc.schedules.FindByID(id)
	if err != nil {
		log.Printf("failed to fetch updated schedule with id %d: %v", id, err)
		http.Error(w, "Unable to fetch updated schedule", http.StatusInternalServerError)
		return
	}

	// Respond with JSON encoded schedule DTO
	json.NewEncoder(w).Encode(updatedSchedule.ToDTO())
}

func (sc *scheduleController) Delete(w http.ResponseWriter, r *http.Request) {
	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	s, ok := sc.requireSchedule(w, r, id)
	if !ok {
		return
	}

	if s.IsDefault {
		http.Error(w, "Default schedules cannot be deleted", http.StatusForbidden)
		return
	}

	// Delete schedule from db
	if err := sc.schedules.Delete(id); err != nil {
		log.Printf("failed to delete schedule with id %d: %v", id, err)
		http.Error(w, "Unable to delete schedule", http.StatusInternalServerError)
		return
	}

	if !reloadBlocker(w, sc.contentBlocker) {
		return
	}

	// Respond with status no content
	w.WriteHeader(http.StatusNoContent)
}
