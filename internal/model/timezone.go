package model

import (
	"errors"
	"io/fs"
	"strings"
	"time"
	_ "time/tzdata" // Distroless images need a bundled IANA timezone database.
)

var ErrInvalidTimezone = errors.New("invalid IANA timezone")

// LoadTimezone resolves a user's IANA timezone. Unspecified means UTC, never server local time.
func LoadTimezone(name string) (*time.Location, error) {
	if name == "" {
		return time.UTC, nil
	}
	// Some hosts also install localtime and alternate zone trees alongside IANA names.
	if !fs.ValidPath(name) || name == "Local" || name == "localtime" || name == "posixrules" || strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/") {
		return nil, ErrInvalidTimezone
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, ErrInvalidTimezone
	}
	return loc, nil
}
