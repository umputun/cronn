---
worth: maybe
where: app/service/service.go:Do
added: 2027-01-01
---
# cronn exits with status 0 when it can't load the crontab at start

When the first load of the crontab fails (an invalid or unreadable file, or a missing one without `--update`),
`Scheduler.Do` logs a warning and returns, and `main` then ends normally with status 0. Docker or systemd set to
restart only on failure leaves cronn stopped, and a script that checks the status sees success. Without
`--log.enabled` the reason isn't printed either.

The fix is to return the error from `Do` and exit non-zero, while a normal shutdown stays 0. The open question is
the effect on deployments: a setup that restarts on failure can then restart cronn repeatedly or hit its retry
limit until the file is fixed. The reason has to be visible without `--log.enabled` for the status to help.

Found while reviewing https://github.com/umputun/cronn/pull/89, which did not introduce it.
