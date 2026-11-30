package controllers

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/services"
)

// A committed mutation must not be resubmitted just to publish its DNS snapshot.
// For a saved list, keep the normal DTO (including its assigned ID) in the response.
func writeDNSPending(w http.ResponseWriter, err error, list *model.ListDTO) {
	log.Printf("database change committed; DNS refresh pending: %v", err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(struct {
		*model.ListDTO
		Message string `json:"message"`
	}{list, "Database change committed; DNS refresh pending. The server will retry automatically."})
}

// reloadBlocker applies an already-persisted change before reporting success.
func reloadBlocker(w http.ResponseWriter, blocker services.ContentBlocker) bool {
	if err := blocker.Reload(); err != nil {
		log.Printf("failed to reload content blocker: %v", err)
		http.Error(w, "Database change saved but could not be applied to DNS blocking", http.StatusInternalServerError)
		return false
	}
	return true
}
