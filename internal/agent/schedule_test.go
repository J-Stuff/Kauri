// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"testing"
	"time"
)

func TestParseSchedule(t *testing.T) {
	for in, want := range map[string]string{
		"every 6h":      "every 6h",
		"every 90m":     "every 1h30m",
		" Every  24H ":  "every 24h",
		"daily 02:00":   "daily 02:00",
		"daily 2:05":    "daily 02:05",
		"manual":        "manual",
		"every 0h":      "",
		"every -1h":     "",
		"every 30s":     "", // shorter than the scheduler's own tick
		"every":         "",
		"daily":         "",
		"daily 24:00":   "",
		"daily 02:60":   "",
		"daily 02:00 x": "",
		"02:00":         "",
		"":              "",
	} {
		s, err := ParseSchedule(in)
		if want == "" {
			if err == nil {
				t.Errorf("ParseSchedule(%q) = %q, want an error", in, s)
			}
			continue
		}
		if err != nil || s.String() != want {
			t.Errorf("ParseSchedule(%q) = %q, %v, want %q", in, s, err, want)
		}
	}
}

func TestScheduleDue(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		if s == "" {
			return time.Time{}
		}
		v, err := time.ParseInLocation("2006-01-02 15:04", s, berlin)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	const created = "2026-06-10 12:00"
	for name, tc := range map[string]struct {
		schedule, last string
		failed         bool
		now            string
		want           bool
	}{
		"manual never":               {"manual", "", false, "2027-06-10 12:00", false},
		"every, first run":           {"every 6h", "", false, created, true},
		"every, too soon":            {"every 6h", "2026-06-11 00:00", false, "2026-06-11 05:59", false},
		"every, due":                 {"every 6h", "2026-06-11 00:00", false, "2026-06-11 06:00", true},
		"daily waits for its time":   {"daily 02:00", "", false, "2026-06-10 23:00", false},
		"daily, first run":           {"daily 02:00", "", false, "2026-06-11 02:00", true},
		"daily, already ran":         {"daily 02:00", "2026-06-11 02:00", false, "2026-06-11 23:59", false},
		"daily, missed while asleep": {"daily 02:00", "2026-06-11 02:00", false, "2026-06-13 09:00", true},
		"daily after a manual run":   {"daily 02:00", "2026-06-11 01:00", false, "2026-06-11 02:00", true},
		"failed, retry too soon":     {"daily 02:00", "2026-06-11 02:00", true, "2026-06-11 02:59", false},
		"failed, retry in an hour":   {"daily 02:00", "2026-06-11 02:00", true, "2026-06-11 03:00", true},
		"failed, short interval":     {"every 15m", "2026-06-11 02:00", true, "2026-06-11 02:15", true},
		"failed, manual":             {"manual", "2026-06-11 02:00", true, "2026-06-11 09:00", false},
		"clock was set back":         {"daily 02:00", "2030-01-01 00:00", false, "2026-06-11 12:00", true},
		// 02:30 doesn't exist on this day; Go moves it to 03:30.
		"daylight saving starts": {"daily 02:30", "2026-03-28 02:30", false, "2026-03-29 03:30", true},
		// 02:30 happens twice on this day, and must only run once.
		"daylight saving ends": {"daily 02:30", "2026-10-25 02:30", false, "2026-10-25 23:00", false},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := ParseSchedule(tc.schedule)
			if err != nil {
				t.Fatal(err)
			}
			if got := s.due(at(created), at(tc.last), tc.failed, at(tc.now)); got != tc.want {
				t.Errorf("due = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("made while the clock was ahead", func(t *testing.T) {
		s, err := ParseSchedule("daily 02:00")
		if err != nil {
			t.Fatal(err)
		}
		if !s.due(at("2030-01-01 00:00"), time.Time{}, false, at("2026-06-11 12:00")) {
			t.Error("the job won't run until 2030")
		}
	})
}
