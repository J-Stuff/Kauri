// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright The Kauri Authors

package agent

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// retryAfter is how soon a failed job runs again, unless it is due earlier.
const retryAfter = time.Hour

// Schedule says when a job runs. The zero Schedule is "manual".
type Schedule struct {
	every        time.Duration // 0 if not used
	daily        bool
	hour, minute int
}

var errSchedule = errors.New(`a schedule looks like "daily 02:00", "every 6h" or "manual"`)

// ParseSchedule reads "daily 02:00" (local time), "every 6h" or "manual".
func ParseSchedule(s string) (Schedule, error) {
	kind, value, _ := strings.Cut(strings.Join(strings.Fields(strings.ToLower(s)), " "), " ")
	switch {
	case kind == "manual" && value == "":
		return Schedule{}, nil
	case kind == "every":
		d, err := time.ParseDuration(value)
		if err != nil {
			return Schedule{}, errSchedule
		}
		if d < time.Minute {
			return Schedule{}, errors.New("a job can't run more than once a minute")
		}
		return Schedule{every: d}, nil
	case kind == "daily":
		t, err := time.Parse("15:04", value)
		if err != nil {
			return Schedule{}, errSchedule
		}
		return Schedule{daily: true, hour: t.Hour(), minute: t.Minute()}, nil
	}
	return Schedule{}, errSchedule
}

// String returns the schedule in the form ParseSchedule reads.
func (s Schedule) String() string {
	switch {
	case s.daily:
		return fmt.Sprintf("daily %02d:%02d", s.hour, s.minute)
	case s.every > 0:
		text := s.every.String() // 6h0m0s
		if strings.HasSuffix(text, "m0s") {
			text = strings.TrimSuffix(text, "0s")
		}
		if strings.HasSuffix(text, "h0m") {
			text = strings.TrimSuffix(text, "0m")
		}
		return "every " + text
	}
	return "manual"
}

// MarshalText implements encoding.TextMarshaler.
func (s Schedule) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (s *Schedule) UnmarshalText(text []byte) (err error) {
	*s, err = ParseSchedule(string(text))
	return err
}

// due reports whether a job should start now. last is when it last started, or
// zero. A run missed while the computer was off is due as soon as it's back.
func (s Schedule) due(created, last time.Time, failed bool, now time.Time) bool {
	if s == (Schedule{}) {
		return false
	}
	if last.After(now) {
		return true // the clock was set back, so last says nothing useful
	}
	if last.IsZero() {
		if s.every > 0 {
			return true
		}
		last, failed = created, false
		if last.After(now) {
			return true // the same goes for created
		}
	}
	next := s.next(last.In(now.Location()))
	if retry := last.Add(retryAfter); failed && retry.Before(next) {
		next = retry
	}
	return !now.Before(next)
}

func (s Schedule) next(after time.Time) time.Time {
	if s.every > 0 {
		return after.Add(s.every)
	}
	y, m, d := after.Date()
	next := time.Date(y, m, d, s.hour, s.minute, 0, 0, after.Location())
	if !next.After(after) {
		next = time.Date(y, m, d+1, s.hour, s.minute, 0, 0, after.Location())
	}
	return next
}
