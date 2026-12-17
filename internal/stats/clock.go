package stats

import "time"

// minPlausible is the earliest time accepted as a set clock. MikroTik boards
// may boot with the clock unset (1970 or the firmware date) until NTP syncs,
// while this container already runs; against such a now every stored day
// looks future-dated and nothing looks old.
var minPlausible = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// clockPlausible reports whether now can be trusted for retention, i.e. the
// router clock has been set.
func clockPlausible(now time.Time) bool { return !now.Before(minPlausible) }
