package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// MinuteRange represents a half-open minute-of-day interval [Start, End) in [0, 1440].
type MinuteRange struct {
	Start int
	End   int
}

// CompiledWhen holds pre-parsed weekday minute intervals for fast, lock-free
// schedule evaluation. Overnight windows are split across day boundaries so
// ActiveAt is a direct lookup on t.Weekday() and minute-of-day.
type CompiledWhen struct {
	days [7][]MinuteRange // Indexed by time.Weekday (Sunday=0 .. Saturday=6)
}

// ActiveAt reports whether the schedule is active at wall-clock time t.
// Callers should pass t converted into the user's configured timezone.
func (c CompiledWhen) ActiveAt(t time.Time) bool {
	minute := t.Hour()*60 + t.Minute()
	for _, r := range c.days[t.Weekday()] {
		if minute >= r.Start && minute < r.End {
			return true
		}
	}
	return false
}

// ParseWhen parses and validates a schedule "when" map (weekday keys -> time windows).
func ParseWhen(when map[string]string) (CompiledWhen, error) {
	var compiled CompiledWhen
	if len(when) == 0 {
		return compiled, fmt.Errorf("schedule when must define at least one day window")
	}

	for daySpec, timeSpec := range when {
		// Parse the comma-separated weekday key (e.g. "mon, tue, weekdays").
		weekdays, err := parseDaySpec(daySpec)
		if err != nil {
			return compiled, fmt.Errorf("invalid day spec %q: %w", daySpec, err)
		}

		// Parse one or more time windows (e.g. "09:00-17:00", "22:00-07:00", "24h").
		windows, err := parseTimeSpec(timeSpec)
		if err != nil {
			return compiled, fmt.Errorf("invalid time spec %q for %q: %w", timeSpec, daySpec, err)
		}

		// Expand each window into per-weekday buckets; split overnight windows at midnight.
		for _, wd := range weekdays {
			for _, w := range windows {
				if w.Start < w.End {
					// Same-day interval: [Start, End) on the listed weekday.
					compiled.days[wd] = append(compiled.days[wd], w)
				} else {
					// Overnight interval (e.g. 22:00-07:00): [Start, 24:00) today and [00:00, End) tomorrow.
					compiled.days[wd] = append(compiled.days[wd], MinuteRange{Start: w.Start, End: 1440})
					nextDay := (wd + 1) % 7
					if w.End > 0 {
						compiled.days[nextDay] = append(compiled.days[nextDay], MinuteRange{Start: 0, End: w.End})
					}
				}
			}
		}
	}

	return compiled, nil
}

func parseDaySpec(spec string) ([]time.Weekday, error) {
	parts := strings.Split(spec, ",")
	var seen [7]bool
	var out []time.Weekday

	add := func(wd time.Weekday) {
		if !seen[wd] {
			seen[wd] = true
			out = append(out, wd)
		}
	}

	for _, raw := range parts {
		token := strings.ToLower(strings.TrimSpace(raw))
		if token == "" {
			return nil, fmt.Errorf("empty weekday token")
		}
		switch token {
		case "sun":
			add(time.Sunday)
		case "mon":
			add(time.Monday)
		case "tue":
			add(time.Tuesday)
		case "wed":
			add(time.Wednesday)
		case "thu":
			add(time.Thursday)
		case "fri":
			add(time.Friday)
		case "sat":
			add(time.Saturday)
		case "weekdays":
			for _, wd := range []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday} {
				add(wd)
			}
		case "weekend":
			add(time.Saturday)
			add(time.Sunday)
		case "daily":
			for wd := time.Sunday; wd <= time.Saturday; wd++ {
				add(wd)
			}
		default:
			return nil, fmt.Errorf("unknown weekday %q (expected mon..sun, weekdays, weekend, or daily)", token)
		}
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("no weekdays specified")
	}
	return out, nil
}

func parseTimeSpec(spec string) ([]MinuteRange, error) {
	parts := strings.Split(spec, ",")
	var ranges []MinuteRange

	for _, raw := range parts {
		token := strings.ToLower(strings.TrimSpace(raw))
		if token == "" {
			return nil, fmt.Errorf("empty time window")
		}

		// Handle full-day shorthand ("24h" -> 00:00..24:00).
		if token == "24h" {
			ranges = append(ranges, MinuteRange{Start: 0, End: 1440})
			continue
		}

		// Split "HH:MM-HH:MM" into start and end clock bounds.
		startStr, endStr, ok := strings.Cut(token, "-")
		if !ok {
			return nil, fmt.Errorf("expected HH:MM-HH:MM or 24h, got %q", token)
		}
		start, err := parseClockMinutes(strings.TrimSpace(startStr), false)
		if err != nil {
			return nil, fmt.Errorf("start time %q: %w", startStr, err)
		}
		end, err := parseClockMinutes(strings.TrimSpace(endStr), true)
		if err != nil {
			return nil, fmt.Errorf("end time %q: %w", endStr, err)
		}

		// Reject zero-length windows where start and end are identical.
		if start == end {
			return nil, fmt.Errorf("empty time window %q (start equals end)", token)
		}
		ranges = append(ranges, MinuteRange{Start: start, End: end})
	}

	if len(ranges) == 0 {
		return nil, fmt.Errorf("no time windows specified")
	}
	return ranges, nil
}

func parseClockMinutes(s string, allow24 bool) (int, error) {
	// Require strict five-character HH:MM format with ASCII digits in all four
	// numeric positions so strconv.Atoi cannot accept signed values like "+9:00".
	if len(s) != 5 || s[2] != ':' || !isASCIIDigit(s[0]) || !isASCIIDigit(s[1]) || !isASCIIDigit(s[3]) || !isASCIIDigit(s[4]) {
		return 0, fmt.Errorf("expected HH:MM")
	}
	hour, err := strconv.Atoi(s[:2])
	if err != nil {
		return 0, fmt.Errorf("invalid hour")
	}
	min, err := strconv.Atoi(s[3:])
	if err != nil {
		return 0, fmt.Errorf("invalid minute")
	}

	// Permit "24:00" only as an exclusive end-of-day bound.
	if allow24 && hour == 24 && min == 0 {
		return 1440, nil
	}
	if hour < 0 || hour > 23 || min < 0 || min > 59 {
		return 0, fmt.Errorf("clock time out of range")
	}
	return hour*60 + min, nil
}

// isASCIIDigit reports whether b is an ASCII decimal digit ('0'-'9').
func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}
