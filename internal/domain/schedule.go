package domain

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Schedule is the inbox check schedule (design section 11.3).
type Schedule struct {
	TimeZone string `json:"time_zone" yaml:"time_zone"`
	// WorkDays uses time.Weekday numbering (0 = Sunday).
	WorkDays []int `json:"work_days" yaml:"work_days"`
	// WorkStartHour and WorkEndHour bound working hours, [start, end).
	WorkStartHour       int `json:"work_start_hour" yaml:"work_start_hour"`
	WorkEndHour         int `json:"work_end_hour" yaml:"work_end_hour"`
	WorkIntervalMinutes int `json:"work_interval_minutes" yaml:"work_interval_minutes"`
	OffIntervalMinutes  int `json:"off_interval_minutes" yaml:"off_interval_minutes"`
}

// DefaultSchedule is Mon–Fri 08:00–18:00, every 15 minutes, hourly otherwise.
func DefaultSchedule() Schedule {
	return Schedule{
		TimeZone:            "UTC",
		WorkDays:            []int{1, 2, 3, 4, 5},
		WorkStartHour:       8,
		WorkEndHour:         18,
		WorkIntervalMinutes: 15,
		OffIntervalMinutes:  60,
	}
}

// Normalize fills defaults and clamps values.
func (s Schedule) Normalize() Schedule {
	d := DefaultSchedule()
	if s.TimeZone == "" {
		s.TimeZone = d.TimeZone
	}
	if _, err := time.LoadLocation(s.TimeZone); err != nil {
		s.TimeZone = "UTC"
	}
	if s.WorkDays == nil {
		s.WorkDays = d.WorkDays
	}
	if s.WorkStartHour < 0 || s.WorkStartHour > 23 {
		s.WorkStartHour = d.WorkStartHour
	}
	if s.WorkEndHour <= s.WorkStartHour || s.WorkEndHour > 24 {
		s.WorkEndHour = d.WorkEndHour
		if s.WorkEndHour <= s.WorkStartHour {
			s.WorkEndHour = s.WorkStartHour + 1
		}
	}
	if s.WorkIntervalMinutes <= 0 {
		s.WorkIntervalMinutes = d.WorkIntervalMinutes
	}
	if s.OffIntervalMinutes <= 0 {
		s.OffIntervalMinutes = d.OffIntervalMinutes
	}
	days := append([]int(nil), s.WorkDays...)
	sort.Ints(days)
	s.WorkDays = days
	return s
}

// Location returns the schedule's time zone.
func (s Schedule) Location() *time.Location {
	loc, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// InWorkingHours reports whether t falls in working hours.
func (s Schedule) InWorkingHours(t time.Time) bool {
	s = s.Normalize()
	lt := t.In(s.Location())
	wd := int(lt.Weekday())
	isDay := false
	for _, d := range s.WorkDays {
		if d == wd {
			isDay = true
			break
		}
	}
	return isDay && lt.Hour() >= s.WorkStartHour && lt.Hour() < s.WorkEndHour
}

// CronEntry is one cron expression with a label.
type CronEntry struct {
	Label string `json:"label" yaml:"label"`
	Cron  string `json:"cron" yaml:"cron"`
}

// Crons renders the schedule as cron expressions in the schedule's time zone.
func (s Schedule) Crons() []CronEntry {
	s = s.Normalize()
	workMin := minuteField(s.WorkIntervalMinutes)
	workHours := hourRange(s.WorkStartHour, s.WorkEndHour-1)
	days := intList(s.WorkDays)
	var out []CronEntry
	if len(s.WorkDays) > 0 {
		out = append(out, CronEntry{Label: "working hours", Cron: fmt.Sprintf("%s %s * * %s", workMin, workHours, days)})
	}
	offStep := s.OffIntervalMinutes / 60
	if offStep < 1 {
		offStep = 1
	}
	var offHours []int
	for h := 0; h < 24; h++ {
		if h < s.WorkStartHour || h >= s.WorkEndHour {
			offHours = append(offHours, h)
		}
	}
	offHours = stepList(offHours, offStep)
	if len(s.WorkDays) > 0 && len(offHours) > 0 {
		out = append(out, CronEntry{Label: "off hours, working days", Cron: fmt.Sprintf("0 %s * * %s", compactHours(offHours), days)})
	}
	var rest []int
	for d := 0; d < 7; d++ {
		in := false
		for _, w := range s.WorkDays {
			if w == d {
				in = true
			}
		}
		if !in {
			rest = append(rest, d)
		}
	}
	if len(rest) > 0 {
		hours := "*"
		if offStep > 1 {
			hours = "*/" + strconv.Itoa(offStep)
		}
		out = append(out, CronEntry{Label: "other days", Cron: fmt.Sprintf("0 %s * * %s", hours, intList(rest))})
	}
	return out
}

func minuteField(interval int) string {
	if interval >= 60 {
		return "0"
	}
	if 60%interval == 0 {
		return "*/" + strconv.Itoa(interval)
	}
	var parts []string
	for m := 0; m < 60; m += interval {
		parts = append(parts, strconv.Itoa(m))
	}
	return strings.Join(parts, ",")
}

func hourRange(a, b int) string {
	if a == b {
		return strconv.Itoa(a)
	}
	return fmt.Sprintf("%d-%d", a, b)
}

func intList(v []int) string {
	if len(v) == 0 {
		return "*"
	}
	// compress consecutive runs
	return compactHours(v)
}

func stepList(v []int, step int) []int {
	if step <= 1 {
		return v
	}
	var out []int
	for i, x := range v {
		if i%step == 0 {
			out = append(out, x)
		}
	}
	return out
}

// compactHours renders [0 1 2 3 18 19 20] as "0-3,18-20".
func compactHours(v []int) string {
	var parts []string
	for i := 0; i < len(v); {
		j := i
		for j+1 < len(v) && v[j+1] == v[j]+1 {
			j++
		}
		if j-i >= 1 {
			parts = append(parts, fmt.Sprintf("%d-%d", v[i], v[j]))
		} else {
			parts = append(parts, strconv.Itoa(v[i]))
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}
