---
worth: maybe
where: app/crontab/crontab.go:parseYAML
added: 2027-01-01
---
# a YAML crontab with a misspelled `jobs` key removes every job

A file with `job:` in place of `jobs:` counts as a crontab without jobs. With `--update` all jobs are removed, with no
warning about the unknown key. I reproduced it on a running cronn.

The fix is to reject unknown top-level keys. It needs a decision first, since a file with an extra key loads today and
would then stop cronn at start. An empty file, a file with only comments, `{}`, `jobs:` and `jobs: []` have to stay
valid.

Found while reviewing https://github.com/umputun/cronn/pull/88, which did not introduce it.
