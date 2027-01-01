---
worth: yes
where: CLAUDE.md
added: 2027-01-01
---
# CLAUDE.md misses the time rewrite in the order of migrate()

"Database Loading Patterns" says that `migrate()` adds missing columns and then `backfillLastResult` fills the last
result. https://github.com/umputun/cronn/pull/84 puts `dropZoneNames` between the two, so correct the line once it is
merged: `dropZoneNames` rewrites times that carry a zone name, before the backfill, which reads them. With the order
swapped, a database from a zone such as Asia/Tehran that still needs the backfill fails to open.
