---
worth: yes
where: app/web/handlers.go:handleToggleJob
added: 2027-01-01
---
# disabling a job is confirmed even when it could not be saved

`handleToggleJob` changes the job in memory, and `persistJobs` only logs a failed write. The handler then answers 200
and the dashboard confirms the change. With a database that can't be written, the job stays off until cronn restarts
and then runs again. I reproduced it with a read-only database file, which `NewSQLiteStore` accepts on purpose.

The fix is to return the error from `persistJobs` to the handler, and to tell the user that the change may be lost on a
restart, or to undo it. The crontab sync also calls `persistJobs` and should keep only logging.

Found while reviewing https://github.com/umputun/cronn/pull/88, which did not introduce it.
