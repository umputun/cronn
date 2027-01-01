---
worth: later
where: app/web/api.go:toAPIJob
added: 2027-01-01
---
# the JSON API gives disabled jobs a next run

`/api/v1/status` and the job history answer include `next_run` for a job with `enabled: false`, as if it were
scheduled. The dashboard shows none for such a job. The README's example for the next job sorts all jobs by
`next_run`, so it can pick a disabled one.

The fix is to leave the field out for disabled jobs in `toAPIJob`. The README's example needs a look in the same
change, since `jq` sorts a missing value first.

Found while reviewing https://github.com/umputun/cronn/pull/88, which did not introduce it.
