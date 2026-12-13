package domain

import (
	"testing"
	"time"
)

func TestDefaultCrons(t *testing.T) {
	got := DefaultSchedule().Crons()
	want := []string{"*/15 8-17 * * 1-5", "0 0-7,18-23 * * 1-5", "0 * * * 0,6"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i].Cron != want[i] {
			t.Errorf("cron %d: got %q want %q", i, got[i].Cron, want[i])
		}
	}
}

func TestCustomCrons(t *testing.T) {
	s := Schedule{TimeZone: "Europe/Zurich", WorkDays: []int{1, 2, 3, 4}, WorkStartHour: 9, WorkEndHour: 17, WorkIntervalMinutes: 20, OffIntervalMinutes: 120}
	got := s.Crons()
	if got[0].Cron != "*/20 9-16 * * 1-4" {
		t.Errorf("work: %q", got[0].Cron)
	}
	if got[1].Cron != "0 0,2,4,6,8,18,20,22 * * 1-4" {
		t.Errorf("off: %q", got[1].Cron)
	}
	if got[2].Cron != "0 */2 * * 0,5-6" {
		t.Errorf("rest: %q", got[2].Cron)
	}
}

func TestInWorkingHours(t *testing.T) {
	s := DefaultSchedule()
	s.TimeZone = "Europe/Zurich"
	loc, _ := time.LoadLocation("Europe/Zurich")
	mon10 := time.Date(2026, 12, 14, 10, 0, 0, 0, loc)
	if !s.InWorkingHours(mon10) {
		t.Error("Monday 10:00 is working time")
	}
	if s.InWorkingHours(mon10.Add(8 * time.Hour)) {
		t.Error("Monday 18:00 is off")
	}
	if s.InWorkingHours(mon10.Add(-48 * time.Hour)) {
		t.Error("Saturday is off")
	}
}

func TestConditionsSince(t *testing.T) {
	c := Conditions{}
	t0 := time.Unix(100, 0)
	c.Set(CondIntegrated, true, "", "", t0)
	c.Set(CondIntegrated, true, "again", "", t0.Add(time.Hour))
	if !c[CondIntegrated].Since.Equal(t0) {
		t.Error("since must not move when status is unchanged")
	}
	c.Set(CondIntegrated, false, "", "", t0.Add(2*time.Hour))
	if !c[CondIntegrated].Since.Equal(t0.Add(2 * time.Hour)) {
		t.Error("since must move on change")
	}
}
