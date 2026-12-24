package main

import "time"

// tickHour is the hour (UTC) of the daily systemd timer tick. The installed
// job's timer unit is generated from this, so the schedule and the timer
// cannot drift apart.
const tickHour = 6

// tickSlack lets a backup taken shortly before the tick count for that tick:
// nobody wants a second backup minutes after setup finishes.
const tickSlack = time.Hour

// tickOf returns the most recent daily tick at or before t.
func tickOf(t time.Time) time.Time {
	t = t.UTC()
	tick := time.Date(t.Year(), t.Month(), t.Day(), tickHour, 0, 0, 0, time.UTC)
	if t.Before(tick) {
		tick = tick.AddDate(0, 0, -1)
	}
	return tick
}

// nextDue is the next tick at which an app backed up at last, with the given
// interval, is due again. A backup belongs to the tick it follows (within
// tickSlack, to the tick it precedes): a first backup taken by setup at
// 15:00 therefore makes the next daily tick due, instead of pushing the
// next backup a day further because the interval was measured from 15:00
// while the timer only ever fires at tickHour. Counting ticks rather than
// elapsed time keeps the gap between scheduled backups at most the
// interval, which is the most data that can be lost.
func nextDue(last time.Time, every Days) time.Time {
	return tickOf(last.Add(tickSlack)).Add(every.Duration())
}
