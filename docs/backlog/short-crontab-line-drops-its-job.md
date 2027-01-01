---
worth: maybe
where: app/crontab/crontab.go:List
added: 2027-01-01
---
# a crontab line with a missing field is ignored and its job removed

A traditional line with too few fields, such as `* * * * backup.sh`, is skipped without an error or a warning.
With `--update` such an edit counts as valid, so the job it held is removed and only its absence shows it. I
reproduced it on a running cronn. The README says that such a line is ignored.

The fix is to reject the file. It needs a decision first, since a crontab that has such a line today and works would
then stop cronn at start after an upgrade. A warning in the log alone has no such cost. Lines such as `MAILTO=root`
have to stay ignored, and an empty file or one with only comments has to stay valid.

Found while reviewing https://github.com/umputun/cronn/pull/88, which did not introduce it.
