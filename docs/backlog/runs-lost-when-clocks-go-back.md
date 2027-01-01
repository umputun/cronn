---
worth: later
where: app/web/persistence/sqlite.go:CleanupOldExecutions
added: 2027-01-01
---
# runs are lost for an hour when clocks go back

`started_at` is stored as local time text and sorted as text. In the hour that repeats when clocks go back, a run
at 01:05 after the change sorts before a run at 01:55 from before it. `CleanupOldExecutions` keeps the newest 50 by
that order, so for a job that runs every minute it deletes each new run right after it is recorded. In a test with
`America/New_York` and a run every minute, none of the five runs recorded after the change was kept.

The same order is used by `RecentRuns`, `JobRuns`, `GetExecutions` and `backfillLastResult`, so they can show or
pick the wrong run as the latest. Only history is affected, the jobs run.

The fix is to order by the actual instant, with the id to break ties. It waits for
https://github.com/umputun/cronn/pull/84, which stores times with a numeric offset (`2026-11-01 01:05:00-05:00`).
SQLite's date functions can read that form, and cannot read the one with the zone name. They keep milliseconds only,
so close starts still need the id.

Found while reviewing that PR, which did not introduce it.
