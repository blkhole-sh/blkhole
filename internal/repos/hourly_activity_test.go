package repos

import (
	"slices"
	"testing"
	"time"
)

func TestHourlyActivityUsesUserWallHours(t *testing.T) {
	for _, tc := range []struct {
		name, zone, start string
		minutes, hours    []int
	}{
		{"repeat hour", "America/New_York", "2026-11-01T04:00:00Z", []int{59, 60, 120, 180}, []int{0, 1, 1, 2}},
		{"skip hour", "America/New_York", "2026-03-08T05:00:00Z", []int{0, 60, 119, 120}, []int{0, 1, 1, 3}},
		{"half-hour DST transition", "Australia/Lord_Howe", "2026-04-04T14:00:00Z", []int{59, 60, 89, 90}, []int{1, 1, 1, 2}},
		{"leap year after final explicit transition", "America/New_York", "2040-12-30T23:00:00Z", []int{0, 60, 120}, []int{18, 19, 20}},
		{"quarter-hour offset at midnight", "Asia/Kathmandu", "2026-05-01T18:00:00Z", []int{14, 15}, []int{23, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupQueryLogTestDB(t)
			defer db.Close()
			zone, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			start, err := time.Parse(time.RFC3339, tc.start)
			if err != nil {
				t.Fatal(err)
			}
			want := make([]int, 24)
			for i, minute := range tc.minutes {
				if _, err := db.Exec(`INSERT INTO query_log (device_hash, timestamp) VALUES ('a', ?)`, start.Add(time.Duration(minute)*time.Minute).Unix()); err != nil {
					t.Fatal(err)
				}
				want[tc.hours[i]]++
			}
			got, err := NewQueryLogRepo(db).GetHourlyActivity([]string{"a"}, start.In(zone), start.Add(4*time.Hour))
			if err != nil || !slices.Equal(want, got["a"]) {
				t.Fatalf("hours = %v, %v; want %v", got["a"], err, want)
			}
		})
	}
}
