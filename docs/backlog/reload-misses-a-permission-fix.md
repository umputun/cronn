---
worth: later
where: app/crontab/crontab.go:Changes
added: 2027-01-01
---
# a crontab made readable again is not loaded

With `--update`, `Changes` records the file's modification time before it reads the file. A new crontab that can't be
read is tried once. A later `chmod` doesn't change that time, so the jobs loaded before keep running until another
edit or a SIGHUP. I reproduced it on a running cronn, and the README names the SIGHUP.

Recording the time only after a successful read fixes this, but then a broken file logs its warning on every check.
It also leaves one case: `loadFromFileParser` reads the file again after `Changes` did, and a failure of only that
second read is still not retried.

Found while reviewing https://github.com/umputun/cronn/pull/88, which did not introduce it.
