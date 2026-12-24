package main

import (
	"testing"
	"time"
)

func at(y int, m time.Month, d, h, min int) time.Time {
	return time.Date(y, m, d, h, min, 0, 0, time.UTC)
}

func TestNextDueCountsTicks(t *testing.T) {
	for _, c := range []struct {
		last  time.Time
		every Days
		want  time.Time
	}{
		// Setup finishes in the afternoon: the next morning's tick is due,
		// not the tick after (measuring from 15:00 would skip it).
		{at(2026, 12, 21, 15, 0), 1, at(2026, 12, 22, 6, 0)},
		{at(2026, 12, 21, 6, 0), 1, at(2026, 12, 22, 6, 0)},
		{at(2026, 12, 21, 6, 1), 1, at(2026, 12, 22, 6, 0)},
		{at(2026, 12, 21, 23, 59), 1, at(2026, 12, 22, 6, 0)},
		// Shortly before the tick counts for that tick (tickSlack).
		{at(2026, 12, 21, 5, 30), 1, at(2026, 12, 22, 6, 0)},
		// Well before the tick belongs to the previous tick.
		{at(2026, 12, 21, 1, 0), 1, at(2026, 12, 21, 6, 0)},
		{at(2026, 12, 21, 15, 0), 14, at(2027, 1, 4, 6, 0)},
		{at(2026, 12, 21, 0, 0), 14, at(2027, 1, 3, 6, 0)},
	} {
		if got := nextDue(c.last, c.every); !got.Equal(c.want) {
			t.Errorf("nextDue(%v, %dd) = %v, want %v", c.last, c.every, got, c.want)
		}
	}
}

func TestAfternoonFirstBackupDoesNotSkipTheNextTick(t *testing.T) {
	dir, _ := liveApp(t)
	s, now := reviver(t, dir, folderStore(t.TempDir()))
	s.Apps["bulto"].Every = 1
	s.Apps["bulto"].Keep = 9
	*now = at(2026, 12, 21, 15, 0)
	must(t, s.Run(ctx, []string{"bulto"}, true)) // setup's first backup

	*now = at(2026, 12, 22, 5, 0) // a manual run before the tick: not due yet
	must(t, s.Run(ctx, []string{"bulto"}, false))
	if count(t, s) != 1 {
		t.Fatal("backed up again before the tick")
	}
	*now = at(2026, 12, 22, 6, 0) // the timer fires: due, 15 hours later
	must(t, s.Run(ctx, []string{"bulto"}, false))
	if count(t, s) != 2 {
		t.Fatal("the 06:00 tick was skipped after a 15:00 first backup")
	}
	*now = at(2026, 12, 23, 6, 0)
	must(t, s.Run(ctx, []string{"bulto"}, false))
	if count(t, s) != 3 {
		t.Fatal("daily ticks stopped being due")
	}
}
