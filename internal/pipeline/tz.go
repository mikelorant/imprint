package pipeline

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // embedded so TZ names resolve in minimal environments
)

// ResolveLocation resolves the timezone from TZ via lookup using the same rules
// as Go's time package: unset TZ returns time.Local, empty TZ="" returns UTC,
// and ":Name" or "Name" is passed to time.LoadLocation.
func ResolveLocation(lookup func(string) (string, bool)) (*time.Location, error) {
	if lookup == nil {
		return time.Local, nil
	}
	tz, ok := lookup("TZ")
	if !ok {
		return time.Local, nil
	}
	if tz == "" {
		return time.UTC, nil
	}
	name := strings.TrimPrefix(tz, ":")
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("invalid TZ %q: %w", tz, err)
	}
	return loc, nil
}
