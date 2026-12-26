package services

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/armon/go-radix"
	"github.com/blkhole-sh/blkhole/internal/config"
)

type listRuleFlags uint8

const (
	ruleBlock listRuleFlags = 1 << iota
	ruleAllow
)

// CompiledList is an immutable, radix-backed representation of a single blocklist.
// Lists defined in config.yml are compiled once and shared across users by pointer.
type CompiledList struct {
	Name  string
	Tree  *radix.Tree // Reversed normalized domain ("com.example") -> listRuleFlags
	Count int
}

// CompileList builds an immutable CompiledList from parsed block/allow rules.
func CompileList(name string, rules []ListRule) *CompiledList {
	tree := radix.New()
	count := 0

	for _, r := range rules {
		domain, ok := config.NormalizeDomain(r.Domain)
		if !ok {
			continue
		}
		key := reverseDomain(domain)
		flag := ruleBlock
		if r.Allowed {
			flag = ruleAllow
		}

		// Merge allow/block bits when the same domain appears more than once in one list.
		if prev, exists := tree.Get(key); exists {
			existing := prev.(listRuleFlags)
			if existing&flag == 0 {
				tree.Insert(key, existing|flag)
				count++
			}
			continue
		}
		tree.Insert(key, flag)
		count++
	}

	return &CompiledList{
		Name:  name,
		Tree:  tree,
		Count: count,
	}
}

// CompiledSchedule binds a pre-parsed schedule window to its active CompiledLists.
type CompiledSchedule struct {
	Name  string
	When  config.CompiledWhen
	Lists []*CompiledList
}

// CompiledDevice holds the immutable effective filter configuration for one device hash.
type CompiledDevice struct {
	Username   string
	AccountGen uint64
	DeviceName string
	DeviceHash string
	Timezone   *time.Location
	Logging    bool
	Baseline   []*CompiledList
	Schedules  []CompiledSchedule
}

// CompiledUser groups a user's compiled devices for CheckDomain diagnostics.
type CompiledUser struct {
	Username string
	Devices  map[string]*CompiledDevice
}

// Decision captures the DNS filter outcome and the winning rule source.
type Decision struct {
	Blocked       bool   `json:"blocked"`
	MatchedDomain string `json:"matched_domain,omitempty"`
	ListName      string `json:"list,omitempty"`
	Source        string `json:"source,omitempty"` // "baseline" or "schedule:<name>"
}

// DomainCheckResult reports a live CheckDomain evaluation for one device.
type DomainCheckResult struct {
	Device string `json:"device"`
	Domain string `json:"domain"`
	Decision
}

// RuntimeSnapshot is the immutable, lock-free state read by every DNS query.
type RuntimeSnapshot struct {
	Upstream        string
	ByDeviceHash    map[string]*CompiledDevice
	ByUser          map[string]*CompiledUser
	GlobalListCount int
}

// NewEmptySnapshot returns an initialized, empty RuntimeSnapshot with the given upstream.
func NewEmptySnapshot(upstream string) *RuntimeSnapshot {
	if upstream == "" {
		upstream = config.DefaultUpstream
	}
	return &RuntimeSnapshot{
		Upstream:     upstream,
		ByDeviceHash: make(map[string]*CompiledDevice),
		ByUser:       make(map[string]*CompiledUser),
	}
}

// Evaluate checks domain for deviceHash at wall-clock time now.
// It returns ok=false when deviceHash is not registered in this snapshot.
func (s *RuntimeSnapshot) Evaluate(domain, deviceHash string, now time.Time) (Decision, *CompiledDevice, bool) {
	if s == nil || deviceHash == "" {
		return Decision{}, nil, false
	}
	dev, ok := s.ByDeviceHash[deviceHash]
	if !ok {
		return Decision{}, nil, false
	}
	return dev.evaluate(domain, now), dev, true
}

// CheckDomain evaluates domain for a user's specific device (or all of their
// devices when deviceName is empty) against the current snapshot.
func (s *RuntimeSnapshot) CheckDomain(username, domain, deviceName string, now time.Time) ([]DomainCheckResult, error) {
	if s == nil {
		return nil, errors.New("snapshot not initialized")
	}
	norm, ok := config.NormalizeDomain(domain)
	if !ok {
		return nil, fmt.Errorf("invalid domain %q", domain)
	}
	user, ok := s.ByUser[username]
	if !ok {
		return nil, fmt.Errorf("user %q not found in snapshot", username)
	}

	// Single-device check when deviceName is explicitly specified.
	if deviceName != "" {
		dev, exists := user.Devices[deviceName]
		if !exists {
			return nil, fmt.Errorf("device %q not found", deviceName)
		}
		return []DomainCheckResult{{
			Device:   dev.DeviceName,
			Domain:   norm,
			Decision: dev.evaluate(norm, now),
		}}, nil
	}

	// Otherwise evaluate across all of the user's devices in deterministic sorted order.
	names := make([]string, 0, len(user.Devices))
	for name := range user.Devices {
		names = append(names, name)
	}
	slices.Sort(names)

	results := make([]DomainCheckResult, 0, len(names))
	for _, name := range names {
		dev := user.Devices[name]
		results = append(results, DomainCheckResult{
			Device:   dev.DeviceName,
			Domain:   norm,
			Decision: dev.evaluate(norm, now),
		})
	}
	return results, nil
}

// activeListRef pairs a CompiledList with its originating label ("baseline" or "schedule:<name>").
type activeListRef struct {
	list   *CompiledList
	source string
}

// evaluate walks candidate domains from most specific to least specific (never
// matching bare TLDs). At each specificity level, any active allow overrides any
// active block at the same level.
func (d *CompiledDevice) evaluate(rawDomain string, now time.Time) Decision {
	norm, ok := config.NormalizeDomain(rawDomain)
	if !ok {
		return Decision{}
	}

	// Collect all lists active right now: baseline + schedules matching wall-clock time in user's TZ.
	localNow := now
	if d.Timezone != nil {
		localNow = now.In(d.Timezone)
	}
	active := make([]activeListRef, 0, len(d.Baseline)+len(d.Schedules))
	for _, l := range d.Baseline {
		active = append(active, activeListRef{list: l, source: "baseline"})
	}
	for _, sched := range d.Schedules {
		if !sched.When.ActiveAt(localNow) {
			continue
		}
		src := "schedule:" + sched.Name
		for _, l := range sched.Lists {
			active = append(active, activeListRef{list: l, source: src})
		}
	}
	if len(active) == 0 {
		return Decision{}
	}

	// Walk from most specific ("a.b.example.com") up to registrable-ish parent ("example.com"),
	// stopping before a bare TLD ("com").
	reversed := reverseDomain(norm)
	for {
		dot := strings.IndexByte(reversed, '.')
		if dot < 0 {
			// Bare TLD reached; never match single-label TLDs.
			break
		}

		// Inspect every active list at this exact specificity level; allow beats block on tie.
		var blockMatch *activeListRef
		for i := range active {
			raw, found := active[i].list.Tree.Get(reversed)
			if !found {
				continue
			}
			flags := raw.(listRuleFlags)
			if flags&ruleAllow != 0 {
				return Decision{
					Blocked:       false,
					MatchedDomain: reverseDomain(reversed),
					ListName:      active[i].list.Name,
					Source:        active[i].source,
				}
			}
			if flags&ruleBlock != 0 && blockMatch == nil {
				blockMatch = &active[i]
			}
		}
		if blockMatch != nil {
			return Decision{
				Blocked:       true,
				MatchedDomain: reverseDomain(reversed),
				ListName:      blockMatch.list.Name,
				Source:        blockMatch.source,
			}
		}

		// Step up one parent level by dropping the rightmost reversed label.
		lastDot := strings.LastIndexByte(reversed, '.')
		if lastDot < 0 {
			break
		}
		reversed = reversed[:lastDot]
	}

	return Decision{}
}

// reverseDomain converts "a.b.example.com" to "com.example.b.a" for radix lookups.
func reverseDomain(domain string) string {
	parts := strings.Split(domain, ".")
	for i := 0; i < len(parts)/2; i++ {
		parts[i], parts[len(parts)-1-i] = parts[len(parts)-1-i], parts[i]
	}
	return strings.Join(parts, ".")
}
