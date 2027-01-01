---
worth: maybe
where: app/web/persistence/sqlite.go:dropZoneNames
added: 2027-01-01
---
# a failed time rewrite can skip the jobs table

`dropZoneNames` goes over the tables in map order, so either one can come first, and it returns at the first error.
When `executions` comes first and its rewrite fails, for example on a nearly full disk, the `jobs` rows are not tried,
although they are few and could still fit.

It matters only in zones whose names Go cannot parse, such as Asia/Tehran. While the jobs still hold times such as
`+0330 +0330`, loading them fails, the crontab sync creates them again as enabled, and the next successful save
overwrites the disabled flag. v1.19.1 does the same whenever it gets past the backfill, so nothing that worked before
is broken.

The fix is an ordered slice with `jobs` first. Found while reviewing https://github.com/umputun/cronn/pull/84, by
reading the code.
