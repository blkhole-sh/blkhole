package controllers

import (
	"encoding/json"
	"log"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/blkhole-sh/blkhole/internal/cache"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/go-chi/chi/v5"
)

// StatsController defines the interface for stats operations
type StatsController interface {
	GetQueryStats(http.ResponseWriter, *http.Request)
}

// statsController implements the StatsController interface
type statsController struct {
	statsCache  cache.StatsCache
	devices     repos.DeviceRepo
	queryLogs   repos.QueryLogRepo
	authService services.AuthService
}

// NewStatsController creates a new StatsController instance
func NewStatsController(statsCache cache.StatsCache, devices repos.DeviceRepo, queryLogs repos.QueryLogRepo, authService services.AuthService) StatsController {
	return &statsController{
		statsCache:  statsCache,
		devices:     devices,
		queryLogs:   queryLogs,
		authService: authService,
	}
}

// GetQueryStats returns aggregated query statistics (total and blocked) for all user devices
func (sc *statsController) GetQueryStats(w http.ResponseWriter, r *http.Request) {
	// Get user ID from URL params
	userIDStr := chi.URLParam(r, "userId")
	userID, err := strconv.Atoi(userIDStr)
	if err != nil {
		log.Printf("failed to parse userId: %v", err)
		http.Error(w, "Invalid userId", http.StatusBadRequest)
		return
	}

	// Users may only read their own stats
	user, ok := currentUser(w, r, sc.authService)
	if !ok {
		return
	}
	if userID != user.ID {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	// Get time range from query params (default to 24h)
	timeRange := r.URL.Query().Get("range")
	if timeRange == "" {
		timeRange = cache.Range24h
	}

	// Validate time range
	if timeRange != cache.Range24h && timeRange != cache.Range7d && timeRange != cache.Range30d {
		http.Error(w, "Invalid time range. Must be 24h, 7d, or 30d", http.StatusBadRequest)
		return
	}

	// Get all devices for the user
	devices, err := sc.devices.FindByUser(userID)
	if err != nil {
		log.Printf("failed to find devices for user %d: %v", userID, err)
		http.Error(w, "Failed to find devices", http.StatusInternalServerError)
		return
	}

	selectedDevices := devices
	selectedDeviceID := 0
	if rawDeviceID := r.URL.Query().Get("deviceId"); rawDeviceID != "" {
		selectedDeviceID, err = strconv.Atoi(rawDeviceID)
		if err != nil || selectedDeviceID <= 0 {
			http.Error(w, "Invalid deviceId", http.StatusBadRequest)
			return
		}
		selectedDevices = nil
		for _, device := range devices {
			if device.ID == selectedDeviceID {
				selectedDevices = []*model.Device{device}
				break
			}
		}
		if len(selectedDevices) == 0 {
			http.Error(w, "Device not found", http.StatusNotFound)
			return
		}
	}

	// Extract device hashes
	deviceHashes := make([]string, 0, len(selectedDevices))
	for _, device := range selectedDevices {
		deviceHashes = append(deviceHashes, device.Hash)
	}

	// Get cache stats (full window, real-time)
	total := sc.statsCache.GetUserCounts(deviceHashes, timeRange)
	blocked := sc.statsCache.GetUserBlockedCounts(deviceHashes, timeRange)

	// Merge with DB stats to recover history lost across restarts.
	// The cache is authoritative for buckets it has (the DB may lag behind
	// unflushed query logs); DB-only buckets fill in pre-restart history.
	var stepSec int64
	var span, qpsWindow time.Duration
	switch timeRange {
	case cache.Range24h:
		stepSec, span, qpsWindow = 60, 24*time.Hour, 5*time.Minute
	case cache.Range7d:
		stepSec, span, qpsWindow = 300, 7*24*time.Hour, 30*time.Minute
	case cache.Range30d:
		stepSec, span, qpsWindow = 3600, 30*24*time.Hour, 2*time.Hour
	}
	now := time.Now().UTC()
	end := now.Truncate(time.Duration(stepSec) * time.Second).Add(time.Duration(stepSec) * time.Second)
	start := end.Add(-span)

	dbTotal, dbBlocked, err := sc.queryLogs.GetAggregatedStats(deviceHashes, start, end, stepSec)
	if err != nil {
		log.Printf("failed to get db stats: %v", err)
	} else {
		total = mergeCounts(total, dbTotal)
		blocked = mergeCounts(blocked, dbBlocked)
	}

	stats := model.QueryStatsDTO{Total: total, Blocked: blocked, Domains: []model.DomainStat{}, Activity: []model.DeviceActivityDTO{}}
	domains, err := sc.queryLogs.GetDomainStats(deviceHashes, start, end, selectedDeviceID == 0, 5)
	if err != nil {
		log.Printf("failed to get domain stats: %v", err)
	} else {
		stats.Domains = domains
	}
	location, err := model.LoadTimezone(user.Timezone)
	if err != nil { // Legacy or invalid stored preference; never use the server's zone.
		location = time.UTC
	}
	activity, activityErr := sc.queryLogs.GetHourlyActivity(deviceHashes, start.In(location), end)
	lastQueries, lastQueryErr := sc.queryLogs.GetLastQueries(deviceHashes)
	if activityErr != nil {
		log.Printf("failed to get hourly activity: %v", activityErr)
		activity = map[string][]int{}
	}
	if lastQueryErr != nil {
		log.Printf("failed to get last query times: %v", lastQueryErr)
		lastQueries = map[string]time.Time{}
	}
	for _, device := range selectedDevices {
		hours := activity[device.Hash]
		if len(hours) != 24 {
			hours = make([]int, 24)
		}
		row := model.DeviceActivityDTO{DeviceID: device.ID, DeviceName: device.Name, Hours: hours}
		if lastQuery, ok := lastQueries[device.Hash]; ok {
			seen := lastQuery
			row.LastQueryAt = &seen
		}
		stats.Activity = append(stats.Activity, row)
	}

	// Taking the larger cache/DB count per second, then the window maximum,
	// is equivalent to taking the larger of the two independent window peaks.
	qpsEnd := now.Truncate(qpsWindow).Add(qpsWindow)
	qpsStart := qpsEnd.Add(-span)
	stats.QPS, stats.BlockedQPS = sc.statsCache.GetUserQPS(deviceHashes, qpsStart, qpsEnd, qpsWindow)
	dbQPS, dbBlockedQPS, err := sc.queryLogs.GetQPSPeaks(deviceHashes, qpsStart, now.Truncate(time.Second).Add(time.Second), qpsWindow)
	if err != nil {
		log.Printf("failed to get db qps stats: %v", err)
	} else {
		mergePeaks(stats.QPS, dbQPS, qpsStart, qpsWindow)
		mergePeaks(stats.BlockedQPS, dbBlockedQPS, qpsStart, qpsWindow)
	}

	// Return JSON response
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(stats); err != nil {
		log.Printf("failed to encode response: %v", err)
	}
}

func mergePeaks(windows, dbPeaks []model.StatCount, start time.Time, width time.Duration) {
	for _, p := range dbPeaks {
		dst := &windows[p.Timestamp.Sub(start)/width]
		if p.Count > dst.Count || (p.Count == dst.Count && p.Timestamp.Before(dst.Timestamp)) {
			*dst = p
		}
	}
}

// mergeCounts merges cache and DB buckets, taking the larger count per bucket.
// Timestamps are normalized to UTC so cache (local) and DB (UTC) buckets for
// the same instant collapse into one.
func mergeCounts(cacheCounts []model.StatCount, dbCounts map[time.Time]int) []model.StatCount {
	merged := make(map[time.Time]int, len(cacheCounts)+len(dbCounts))
	for ts, count := range dbCounts {
		merged[ts.UTC()] = count
	}
	for _, s := range cacheCounts {
		ts := s.Timestamp.UTC()
		if s.Count > merged[ts] {
			merged[ts] = s.Count
		}
	}

	result := make([]model.StatCount, 0, len(merged))
	for ts, count := range merged {
		result = append(result, model.StatCount{Timestamp: ts, Count: count})
	}

	// Sort by timestamp for proper chart rendering
	sort.Slice(result, func(i, j int) bool {
		return result[i].Timestamp.Before(result[j].Timestamp)
	})

	return result
}
