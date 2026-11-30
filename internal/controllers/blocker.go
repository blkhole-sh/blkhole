package controllers

import (
	"log"
	"net/http"

	"github.com/blkhole-sh/blkhole/internal/services"
)

// reloadBlocker applies an already-persisted change before reporting success.
func reloadBlocker(w http.ResponseWriter, blocker services.ContentBlocker) bool {
	if err := blocker.Reload(); err != nil {
		log.Printf("failed to reload content blocker: %v", err)
		http.Error(w, "Database change saved but could not be applied to DNS blocking", http.StatusInternalServerError)
		return false
	}
	return true
}
