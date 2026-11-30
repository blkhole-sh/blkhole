// Package model defines the data structures used throughout the blkhole DNS blocker application.
package model

import "time"

// User represents a user in the system
type User struct {
	ID               int    `json:"id"`
	Name             string `json:"name"`
	Email            string `json:"email"`
	Timezone         string `json:"timezone"`
	PasswordHash     string `json:"-"`
	TwoFactorVersion int64  `json:"-"`
	TwoFactorEnabled bool   `json:"twoFactorEnabled"`
	DeviceIDs        []int  `json:"deviceIds"`
	ListIDs          []int  `json:"listIds"`
	ScheduleIDs      []int  `json:"scheduleIds"`
}

type OS string

// OS represents the operating system type
const (
	MacOS   OS = "macOS"
	IOS     OS = "iOS"
	Android OS = "Android"
	Linux   OS = "Linux"
	Windows OS = "Windows"
)

// Device represents a device in the system
type Device struct {
	ID            int      `json:"id"`
	Hash          string   `json:"hash"`
	Name          string   `json:"name"`
	OS            OS       `json:"os"`
	UserID        int      `json:"userId"`
	ScheduleIDs   []int    `json:"-"`
	ScheduleNames []string `json:"-"`
	LastQueryAt   *int64   `json:"-"`
}

// Domain represents a domain with its id in the system
type Domain struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Rule represents a domain rule with allow/block behavior
type Rule struct {
	ID       int  `json:"id"`
	DomainID int  `json:"domainId"`
	Allowed  bool `json:"allowed"`
}

// ListMetadataPatch distinguishes omitted PATCH fields from an explicit empty value.
type ListMetadataPatch struct {
	Name, Description *string
}

// List represents a list of domain rules
type List struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Source      string `json:"source"`
	UserID      int    `json:"userId"`
	Rules       []Rule `json:"rules"`
	RuleCount   int    `json:"-"`
	ScheduleIDs []int  `json:"scheduleIds"`
	ID          int    `json:"id"`
	Count       int    `json:"count"`
	IsDefault   bool   `json:"isDefault"`
}

// Schedule represents a time-based schedule
type Schedule struct {
	StartTime   string   `json:"startTime"`
	EndTime     string   `json:"endTime"`
	Name        string   `json:"name"`
	Active      bool     `json:"active"`
	UserID      int      `json:"userId"`
	DeviceIDs   []int    `json:"deviceIds"`
	DeviceNames []string `json:"-"`
	RuleIDs     []int    `json:"ruleIds"`
	ListIDs     []int    `json:"listIds"`
	ListNames   []string `json:"-"`
	Monday      bool     `json:"monday"`
	Tuesday     bool     `json:"tuesday"`
	Wednesday   bool     `json:"wednesday"`
	Thursday    bool     `json:"thursday"`
	Friday      bool     `json:"friday"`
	Saturday    bool     `json:"saturday"`
	Sunday      bool     `json:"sunday"`
	ID          int      `json:"id"`
	IsDefault   bool     `json:"isDefault"`

	// OwnerTimezone comes from the user record, not the schedule request body.
	OwnerTimezone string `json:"-"`
}

// QueryLog represents a single logged DNS query
type QueryLog struct {
	ID         int    `json:"id"`
	DeviceHash string `json:"deviceHash"`
	Domain     string `json:"domain"`
	Blocked    bool   `json:"blocked"`
	Timestamp  int64  `json:"timestamp"`
}

// QueryLogDTO adds display-ready device data to a query log entry.
type QueryLogDTO struct {
	ID         int    `json:"id"`
	DeviceID   int    `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	Domain     string `json:"domain"`
	Blocked    bool   `json:"blocked"`
	Timestamp  int64  `json:"timestamp"`
}

// DomainStat contains the query totals used by dashboard domain rankings.
type DomainStat struct {
	Domain  string `json:"domain"`
	Count   int    `json:"count"`
	Blocked int    `json:"blocked"`
}

// DeviceSchedule represents the many-to-many relationship between devices and schedules
type DeviceSchedule struct {
	DeviceID   int `json:"deviceId"`
	ScheduleID int `json:"scheduleId"`
}

// ScheduleRule represents the many-to-many relationship between schedules and rules
type ScheduleRule struct {
	ScheduleID int `json:"scheduleId"`
	RuleID     int `json:"ruleId"`
}

// ScheduleList represents the many-to-many relationship between schedules and lists
type ScheduleList struct {
	ScheduleID int `json:"scheduleId"`
	ListID     int `json:"listId"`
}

// ListRule represents the many-to-many relationship between lists and rules
type ListRule struct {
	ListID int `json:"listId"`
	RuleID int `json:"ruleId"`
}

// Quote represents a quote with author
type Quote struct {
	Quote  string `json:"quote"`
	Author string `json:"author"`
}

// IsAdmin reports whether this is the instance administrator's account.
func (u User) IsAdmin() bool { return u.ID == 1 }

// ToDTO converts a User model to UserDTO with counts
func (u User) ToDTO() UserDTO {
	return UserDTO{
		ID:               u.ID,
		Name:             u.Name,
		Email:            u.Email,
		Timezone:         u.Timezone,
		IsAdmin:          u.IsAdmin(),
		TwoFactorEnabled: u.TwoFactorEnabled,
		Devices:          len(u.DeviceIDs),
		Lists:            len(u.ListIDs),
		Schedules:        len(u.ScheduleIDs),
	}
}

// SetupHostname returns the device endpoint on the configured instance domain.
func (d Device) SetupHostname(domain string) string { return d.Hash + "." + domain }

// ToDTO converts a Device model to DeviceDTO with schedule IDs and names
func (d Device) ToDTO(domain string) DeviceDTO {
	if d.ScheduleIDs == nil {
		d.ScheduleIDs = []int{}
	}
	if d.ScheduleNames == nil {
		d.ScheduleNames = []string{}
	}
	var lastQueryAt *time.Time
	if d.LastQueryAt != nil {
		value := time.Unix(*d.LastQueryAt, 0).UTC()
		lastQueryAt = &value
	}
	return DeviceDTO{
		ID:            d.ID,
		Hash:          d.Hash,
		SetupHostname: d.SetupHostname(domain),
		Name:          d.Name,
		OS:            d.OS,
		UserID:        d.UserID,
		ScheduleIDs:   d.ScheduleIDs,
		ScheduleNames: d.ScheduleNames,
		LastQueryAt:   lastQueryAt,
	}
}

// ToDTO converts a List model to ListDTO with counts
func (l List) ToDTO() ListDTO {
	rules := l.RuleCount
	if len(l.Rules) > 0 {
		rules = len(l.Rules)
	}

	return ListDTO{
		ID:          l.ID,
		Name:        l.Name,
		Description: l.Description,
		Source:      l.Source,
		UserID:      l.UserID,
		Rules:       rules,
		Schedules:   len(l.ScheduleIDs),
		IsDefault:   l.IsDefault,
	}
}

// ToDTO converts Schedule model to ScheduleDTO with device and list names
func (s Schedule) ToDTO() ScheduleDTO {
	if s.DeviceNames == nil {
		s.DeviceNames = []string{}
	}
	if s.ListNames == nil {
		s.ListNames = []string{}
	}
	return ScheduleDTO{
		StartTime:   s.StartTime,
		EndTime:     s.EndTime,
		Name:        s.Name,
		Active:      s.Active,
		UserID:      s.UserID,
		DeviceIDs:   s.DeviceIDs,
		RuleIDs:     s.RuleIDs,
		ListIDs:     s.ListIDs,
		DeviceNames: s.DeviceNames,
		Rules:       len(s.RuleIDs),
		ListNames:   s.ListNames,
		Monday:      s.Monday,
		Tuesday:     s.Tuesday,
		Wednesday:   s.Wednesday,
		Thursday:    s.Thursday,
		Friday:      s.Friday,
		Saturday:    s.Saturday,
		Sunday:      s.Sunday,
		ID:          s.ID,
		IsDefault:   s.IsDefault,
	}
}
