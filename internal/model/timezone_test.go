package model

import (
	"errors"
	"testing"
	"time"
)

func TestLoadTimezone(t *testing.T) {
	for _, name := range []string{"", "UTC"} {
		if loc, err := LoadTimezone(name); err != nil || loc != time.UTC {
			t.Errorf("LoadTimezone(%q) = %v, %v; want UTC", name, loc, err)
		}
	}
	if loc, err := LoadTimezone("Asia/Kathmandu"); err != nil || loc.String() != "Asia/Kathmandu" {
		t.Fatalf("LoadTimezone(Asia/Kathmandu) = %v, %v", loc, err)
	}
	for _, name := range []string{"Local", "localtime", "posixrules", "posix/Europe/Berlin", "./localtime", "Europe//Berlin", "Not/AZone", " UTC "} {
		if _, err := LoadTimezone(name); !errors.Is(err, ErrInvalidTimezone) {
			t.Errorf("LoadTimezone(%q) error = %v; want ErrInvalidTimezone", name, err)
		}
	}
}
