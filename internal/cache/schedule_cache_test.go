package cache

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/blkhole-sh/blkhole/internal/model"
)

func TestTimeStringToSlot(t *testing.T) {
	tests := []struct {
		timeStr  string
		expected uint16
	}{
		{"00:00", 0},
		{"00:05", 1},
		{"01:00", 12},  // 1 * 12 + 0
		{"12:30", 150}, // 12 * 12 + 30/5 = 144 + 6 = 150
		{"23:55", 287}, // 23 * 12 + 55/5 = 276 + 11 = 287
		{"24:00", 0},   // invalid hour
		{"12:60", 0},   // invalid minute
		{"invalid", 0}, // invalid format
		{"12", 0},      // missing minute
	}

	for _, tc := range tests {
		t.Run(tc.timeStr, func(t *testing.T) {
			result := timeStringToSlot(tc.timeStr)
			if result != tc.expected {
				t.Errorf("timeStringToSlot(%q) = %d; want %d", tc.timeStr, result, tc.expected)
			}
		})
	}
}

func TestScheduleWindow_CoversSlot(t *testing.T) {
	morning := convertToWindow(&model.Schedule{
		Active:    true,
		Monday:    true,
		StartTime: "09:00",
		EndTime:   "10:00",
	})
	allDay := convertToWindow(&model.Schedule{
		Active:    true,
		Tuesday:   true,
		StartTime: "00:00",
		EndTime:   "00:00",
	})
	overnight := convertToWindow(&model.Schedule{
		Active:    true,
		Monday:    true,
		StartTime: "22:00",
		EndTime:   "06:00",
	})
	sundayNight := convertToWindow(&model.Schedule{Active: true, Sunday: true, StartTime: "22:00", EndTime: "06:00"})
	inactive := convertToWindow(&model.Schedule{
		Active:    false,
		Monday:    true,
		StartTime: "00:00",
		EndTime:   "00:00",
	})

	tests := []struct {
		name   string
		window scheduleWindow
		day    uint8
		slot   uint16
		want   bool
	}{
		{"morning at 09:00", morning, 0, timeStringToSlot("09:00"), true},
		{"morning at 10:00", morning, 0, timeStringToSlot("10:00"), false},
		{"morning at 10:05 just after end", morning, 0, timeStringToSlot("10:05"), false},
		{"morning at 08:55 just before start", morning, 0, timeStringToSlot("08:55"), false},
		{"morning at 11:00 same 3h-band as window", morning, 0, timeStringToSlot("11:00"), false},
		{"morning on wrong day", morning, 1, timeStringToSlot("09:30"), false},
		{"all day at midnight", allDay, 1, timeStringToSlot("00:00"), true},
		{"all day at 23:55", allDay, 1, timeStringToSlot("23:55"), true},
		{"all day on wrong day", allDay, 0, timeStringToSlot("12:00"), false},
		{"overnight at 23:00", overnight, 0, timeStringToSlot("23:00"), true},
		{"Monday early before overnight starts", overnight, 0, timeStringToSlot("05:00"), false},
		{"Tuesday overnight continuation", overnight, 1, timeStringToSlot("05:00"), true},
		{"Tuesday exclusive end", overnight, 1, timeStringToSlot("06:00"), false},
		{"Tuesday after end", overnight, 1, timeStringToSlot("06:05"), false},
		{"Sunday to Monday continuation", sundayNight, 0, timeStringToSlot("05:00"), true},
		{"overnight at 12:00", overnight, 0, timeStringToSlot("12:00"), false},
		{"inactive schedule never covers", inactive, 0, timeStringToSlot("12:00"), false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.window.coversSlot(tc.day, tc.slot)
			if got != tc.want {
				t.Errorf("coversSlot(%d, %d) = %v; want %v", tc.day, tc.slot, got, tc.want)
			}
		})
	}
}

func TestScheduleCache_LoadRuleMappings(t *testing.T) {
	sc := NewScheduleCache().(*scheduleCache)
	directRules := []*model.ScheduleRule{
		{ScheduleID: 1, RuleID: 100},
		{ScheduleID: 1, RuleID: 101},
	}
	scheduleLists := []*model.ScheduleList{
		{ScheduleID: 1, ListID: 10},
		{ScheduleID: 2, ListID: 10},
	}
	listRules := []*model.ListRule{
		{ListID: 10, RuleID: 200},
		{ListID: 10, RuleID: 201},
	}

	sc.Load(nil, directRules, scheduleLists, listRules)
	snapshot := sc.current()

	if len(snapshot.scheduleRuleSet[1]) != 2 {
		t.Errorf("scheduleRuleSet[1] has %d entries; want 2", len(snapshot.scheduleRuleSet[1]))
	}
	if len(snapshot.scheduleRuleSet[2]) != 0 {
		t.Errorf("scheduleRuleSet[2] has %d entries; want 0", len(snapshot.scheduleRuleSet[2]))
	}
	if len(snapshot.scheduleToLists[1]) != 1 || snapshot.scheduleToLists[1][0] != 10 {
		t.Errorf("scheduleToLists[1] = %v; want [10]", snapshot.scheduleToLists[1])
	}
	if len(snapshot.scheduleToLists[2]) != 1 || snapshot.scheduleToLists[2][0] != 10 {
		t.Errorf("scheduleToLists[2] = %v; want [10]", snapshot.scheduleToLists[2])
	}
	if len(snapshot.listRuleSet[10]) != 2 {
		t.Errorf("listRuleSet[10] has %d entries; want 2", len(snapshot.listRuleSet[10]))
	}
}

func TestScheduleCache_HasRule(t *testing.T) {
	sc := NewScheduleCache()
	directRules := []*model.ScheduleRule{
		{ScheduleID: 1, RuleID: 10},
		{ScheduleID: 1, RuleID: 20},
		{ScheduleID: 2, RuleID: 30},
	}
	scheduleLists := []*model.ScheduleList{
		{ScheduleID: 3, ListID: 100},
		{ScheduleID: 4, ListID: 100},
		{ScheduleID: 4, ListID: 200},
	}
	listRules := []*model.ListRule{
		{ListID: 100, RuleID: 40},
		{ListID: 100, RuleID: 50},
		{ListID: 200, RuleID: 60},
	}
	sc.Load(nil, directRules, scheduleLists, listRules)

	tests := []struct {
		name        string
		scheduleIDs []int
		ruleID      int
		want        bool
	}{
		{"Empty inputs", nil, 0, false},
		{"No schedules", nil, 10, false},
		{"No rule", []int{1}, 0, false},
		{"Direct rule", []int{1}, 20, true},
		{"Inactive direct rule", []int{1}, 30, false},
		{"Multiple schedules", []int{1, 2}, 30, true},
		{"Shared list", []int{3}, 50, true},
		{"Second subscribed list", []int{4}, 60, true},
		{"Unsubscribed list", []int{3}, 60, false},
		{"Unknown schedule", []int{99}, 10, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := sc.HasRule(tc.scheduleIDs, tc.ruleID)
			if got != tc.want {
				t.Errorf("HasRule(%v, %d) = %v; want %v", tc.scheduleIDs, tc.ruleID, got, tc.want)
			}
		})
	}
}

func TestScheduleCache_LoadClearsStaleEntries(t *testing.T) {
	sc := NewScheduleCache()
	old := model.Schedule{ID: 1, Active: true, StartTime: "00:00", EndTime: "00:00", Monday: true, Tuesday: true, Wednesday: true, Thursday: true, Friday: true, Saturday: true, Sunday: true}
	next := old
	next.ID = 2
	sc.Load(
		[]*model.Schedule{&old},
		[]*model.ScheduleRule{{ScheduleID: 1, RuleID: 10}},
		[]*model.ScheduleList{{ScheduleID: 1, ListID: 100}},
		[]*model.ListRule{{ListID: 100, RuleID: 20}},
	)
	sc.Load(
		[]*model.Schedule{&next},
		[]*model.ScheduleRule{{ScheduleID: 2, RuleID: 30}},
		[]*model.ScheduleList{{ScheduleID: 2, ListID: 200}},
		[]*model.ListRule{{ListID: 200, RuleID: 40}},
	)

	if active := sc.FilterActiveSchedules([]int{1, 2}); len(active) != 1 || active[0] != 2 {
		t.Errorf("active schedules after replacement = %v; want [2]", active)
	}
	if sc.HasRule([]int{1}, 10) || sc.HasRule([]int{1}, 20) {
		t.Error("old schedule rules remained after reload")
	}
	if !sc.HasRule([]int{2}, 30) {
		t.Error("new direct schedule rule missing after reload")
	}
	if !sc.HasRule([]int{2}, 40) {
		t.Error("new list schedule rule missing after reload")
	}
}

func TestScheduleCache_FilterActiveSchedules(t *testing.T) {
	sc := NewScheduleCache()

	allDays := model.Schedule{
		Monday:    true,
		Tuesday:   true,
		Wednesday: true,
		Thursday:  true,
		Friday:    true,
		Saturday:  true,
		Sunday:    true,
	}

	// An always-active schedule
	s1 := allDays
	s1.ID = 1
	s1.Active = true
	s1.StartTime = "00:00"
	s1.EndTime = "00:00"

	// A never-active schedule (no days)
	s2 := &model.Schedule{
		ID:        2,
		Active:    true,
		StartTime: "00:00",
		EndTime:   "00:00",
	}

	// A deactivated schedule that would otherwise always be active
	s3 := allDays
	s3.ID = 3
	s3.Active = false
	s3.StartTime = "00:00"
	s3.EndTime = "00:00"

	sc.Load([]*model.Schedule{&s1, s2, &s3}, nil, nil, nil)

	// s1 is guaranteed active (all days, all day), s2 is guaranteed inactive
	// (no days), s3 is guaranteed inactive (active flag unset), 4 is unknown.
	active := sc.FilterActiveSchedules([]int{1, 2, 3, 4})
	if len(active) != 1 || active[0] != 1 {
		t.Errorf("FilterActiveSchedules([1, 2, 3, 4]) = %v; want [1]", active)
	}

	empty := sc.FilterActiveSchedules([]int{})
	if len(empty) != 0 {
		t.Errorf("FilterActiveSchedules([]) = %v; want []", empty)
	}
}

func TestScheduleCache_FilterByOwnerTimezone(t *testing.T) {
	sc := NewScheduleCache()
	ny := model.Schedule{ID: 1, OwnerTimezone: "America/New_York", Active: true, Monday: true, StartTime: "09:00", EndTime: "17:00"}
	utc := ny
	utc.ID, utc.OwnerTimezone = 2, "UTC"
	sc.Load([]*model.Schedule{&ny, &utc}, nil, nil, nil)
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2026, time.November, 30, 21, 59, 59, 0, time.UTC))) // 16:59:59 Monday in New York
		if got := sc.FilterActiveSchedules([]int{1, 2}); !slices.Equal(got, []int{1}) {
			t.Fatalf("16:59:59 in New York: active IDs = %v, want [1]", got)
		}
		time.Sleep(time.Second)
		if got := sc.FilterActiveSchedules([]int{1, 2}); len(got) != 0 {
			t.Errorf("17:00:00 in New York: active IDs = %v, want none", got)
		}
	})
}

func TestScheduleActiveAtLocalWallTime(t *testing.T) {
	const ny = "America/New_York"
	for _, tc := range []struct {
		name, zone, start, end, instant string
		day                             time.Weekday
		want                            bool
	}{
		{"local Sunday before midnight", ny, "22:00", "00:00", "2026-11-30T04:59:59Z", time.Sunday, true},
		{"local midnight end", ny, "22:00", "00:00", "2026-11-30T05:00:00Z", time.Sunday, false},
		{"overnight belongs to local Sunday", ny, "22:00", "06:00", "2026-11-30T10:59:59Z", time.Sunday, true},
		{"overnight does not belong to local Monday", ny, "22:00", "06:00", "2026-11-30T10:59:59Z", time.Monday, false},
		{"overnight end", ny, "22:00", "06:00", "2026-11-30T11:00:00Z", time.Sunday, false},
		{"equal times select the entire local day", ny, "08:00", "08:00", "2026-11-30T04:59:59Z", time.Sunday, true},
		{"spring forward before gap", ny, "01:30", "03:00", "2026-03-08T06:59:59Z", time.Sunday, true},
		{"spring forward jumps to end", ny, "01:30", "03:00", "2026-03-08T07:00:00Z", time.Sunday, false},
		{"fall back first 01:30", ny, "01:30", "02:00", "2026-11-01T05:30:00Z", time.Sunday, true},
		{"fall back second 01:30", ny, "01:30", "02:00", "2026-11-01T06:30:00Z", time.Sunday, true},
		{"empty timezone uses UTC", "", "09:00", "17:00", "2026-11-30T23:00:00+10:00", time.Monday, true},
		{"invalid timezone uses UTC", "Missing/Zone", "09:00", "17:00", "2026-11-30T23:00:00+10:00", time.Monday, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tc.instant)
			if err != nil {
				t.Fatal(err)
			}
			s := &model.Schedule{OwnerTimezone: tc.zone, Active: true, Monday: tc.day == time.Monday, Sunday: tc.day == time.Sunday, StartTime: tc.start, EndTime: tc.end}
			if got := ScheduleActiveAt(s, now); got != tc.want {
				t.Errorf("ScheduleActiveAt(%v) = %v, want %v", now, got, tc.want)
			}
		})
	}
}
