package controllers

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"

	"github.com/go-chi/chi/v5"
)

// ListController defines the interface for list operations
type ListController interface {
	Create(http.ResponseWriter, *http.Request)
	FindByID(http.ResponseWriter, *http.Request)
	FindByUser(http.ResponseWriter, *http.Request)
	Update(http.ResponseWriter, *http.Request)
	Delete(http.ResponseWriter, *http.Request)
}

// listController implements the ListController interface
type listController struct {
	lists       repos.ListRepo
	listService services.ListService
	authService services.AuthService
}

// NewListController creates a new ListController instance
func NewListController(listRepo repos.ListRepo, listService services.ListService, authService services.AuthService) ListController {
	return &listController{
		lists:       listRepo,
		listService: listService,
		authService: authService,
	}
}

// requireList loads the list with the given id and verifies it belongs to the
// authenticated user. On failure it writes an error response and returns false.
func (lc *listController) requireList(w http.ResponseWriter, r *http.Request, id int) (*model.List, bool) {
	user, ok := currentUser(w, r, lc.authService)
	if !ok {
		return nil, false
	}

	l, err := lc.lists.FindByID(id)
	if err != nil {
		log.Printf("unable to find blocklist in db: %v", err)
		http.Error(w, "Unable to find blocklist in db", http.StatusNotFound)
		return nil, false
	}

	if l.UserID != user.ID {
		log.Printf("user %d attempted to access list %d owned by %d", user.ID, l.ID, l.UserID)
		http.Error(w, "Forbidden", http.StatusForbidden)
		return nil, false
	}

	return l, true
}

// Bound the raw request before decoding (including chunked requests), then
// separately bound the decoded source. Allow space for JSON escaping and fields.
const maxListRequestBytes = services.MaxListSourceBytes * 2

type listInput struct {
	model.ListMetadataPatch
	Source *string
}

func decodeListInput(w http.ResponseWriter, r *http.Request, l *model.List, maxBytes int64) (listInput, bool) {
	var input listInput
	if r.ContentLength > maxBytes {
		http.Error(w, "List request too large", http.StatusRequestEntityTooLarge)
		return input, false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	err := dec.Decode(&input)
	if err == nil {
		_, err = dec.Token()
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("multiple JSON values")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "List request too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "Invalid list request", http.StatusBadRequest)
		}
		return input, false
	}
	if input.Name != nil {
		l.Name = *input.Name
	}
	if input.Description != nil {
		l.Description = *input.Description
	}
	if input.Source != nil {
		if len(*input.Source) > services.MaxListSourceBytes {
			http.Error(w, "List source too large", http.StatusRequestEntityTooLarge)
			return input, false
		}
		l.Source = *input.Source
	}
	return input, true
}

func (lc *listController) load(w http.ResponseWriter, r *http.Request, l *model.List, patch model.ListMetadataPatch) {
	if err := lc.listService.LoadList(r.Context(), l, patch); err != nil {
		switch {
		case errors.Is(err, services.ErrDNSReloadPending):
			dto := l.ToDTO()
			writeDNSPending(w, err, &dto)
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "List no longer exists", http.StatusConflict)
		case errors.Is(err, services.ErrListTooLarge):
			http.Error(w, "List source too large", http.StatusRequestEntityTooLarge)
		case errors.Is(err, services.ErrListSource):
			http.Error(w, "Invalid or unavailable list source", http.StatusBadRequest)
		default:
			log.Printf("failed to save list %d: %v", l.ID, err)
			http.Error(w, "Unable to save list", http.StatusInternalServerError)
		}
		return
	}
	json.NewEncoder(w).Encode(l.ToDTO())
}

func (lc *listController) Create(w http.ResponseWriter, r *http.Request) {
	user, ok := currentUser(w, r, lc.authService)
	if !ok {
		return
	}
	l := &model.List{UserID: user.ID}
	input, ok := decodeListInput(w, r, l, maxListRequestBytes)
	if !ok {
		return
	}
	lc.load(w, r, l, input.ListMetadataPatch)
}

func (lc *listController) FindByID(w http.ResponseWriter, r *http.Request) {
	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	// Find list in db and verify ownership
	l, ok := lc.requireList(w, r, id)
	if !ok {
		return
	}

	// Respond with JSON encoded list DTO
	json.NewEncoder(w).Encode(l.ToDTO())
}

func (lc *listController) FindByUser(w http.ResponseWriter, r *http.Request) {
	// Get user ID from url params
	userID, err := strconv.Atoi(chi.URLParam(r, "userId"))
	if err != nil {
		log.Printf("unable to parse userId from path parameter: %v", err)
		http.Error(w, "Unable to parse userId from path parameter", http.StatusBadRequest)
		return
	}

	// Users may only list their own blocklists
	user, ok := currentUser(w, r, lc.authService)
	if !ok {
		return
	}
	if userID != user.ID {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Find lists in db
	l, err := lc.lists.FindByUser(userID)
	if err != nil {
		log.Printf("unable to find blocklists in db: %v", err)
		http.Error(w, "Unable to find blocklists in db", http.StatusNotFound)
		return
	}

	// Convert to DTOs with counts instead of arrays
	var listDTOs []model.ListDTO
	if l == nil {
		listDTOs = []model.ListDTO{}
	} else {
		listDTOs = make([]model.ListDTO, len(l))
		for i, list := range l {
			listDTOs[i] = list.ToDTO()
		}
	}

	// Respond with JSON encoded list DTOs
	json.NewEncoder(w).Encode(listDTOs)
}

func (lc *listController) Update(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		http.Error(w, "Invalid list ID", http.StatusBadRequest)
		return
	}
	l, ok := lc.requireList(w, r, id)
	if !ok {
		return
	}
	input, ok := decodeListInput(w, r, l, maxListRequestBytes)
	if !ok {
		return
	}
	if input.Source == nil {
		if err := lc.lists.Update(l, input.ListMetadataPatch); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "List no longer exists", http.StatusConflict)
				return
			}
			http.Error(w, "Unable to update list", http.StatusInternalServerError)
			return
		}
		json.NewEncoder(w).Encode(l.ToDTO())
		return
	}
	lc.load(w, r, l, input.ListMetadataPatch)
}

func (lc *listController) Delete(w http.ResponseWriter, r *http.Request) {
	// Get id from url params
	id, err := strconv.Atoi(chi.URLParam(r, "id"))
	if err != nil {
		log.Printf("unable to parse id from path parameter: %v", err)
		http.Error(w, "Unable to parse id from path parameter", http.StatusBadRequest)
		return
	}

	l, ok := lc.requireList(w, r, id)
	if !ok {
		return
	}

	if l.IsDefault {
		http.Error(w, "Default lists cannot be deleted", http.StatusForbidden)
		return
	}

	// Delete blocklist from db
	if err := lc.listService.Delete(id); err != nil {
		if errors.Is(err, services.ErrDNSReloadPending) {
			writeDNSPending(w, err, nil)
			return
		}
		log.Printf("failed to delete list %d: %v", id, err)
		http.Error(w, "Unable to delete list", http.StatusInternalServerError)
		return
	}

	// Respond with status no content
	w.WriteHeader(http.StatusNoContent)
}
