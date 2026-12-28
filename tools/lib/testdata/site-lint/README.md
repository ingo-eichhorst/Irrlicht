# site-lint mutation corpus

Two miniature sites. `clean/` satisfies every check in `tools/site-lint.sh`;
`broken/` carries exactly one instance of each finding the linter can report.

## Why every file ends in `.in`

These are deliberately-broken fixtures. `broken/index.html.in` has no `<title>`
on purpose — it is how `tools/lib/site-lint_test.sh` proves the missing-title
check fires.

Committed as `.html`, SonarCloud read them as production pages on PR #1943: the
missing title was reported as a **BUG** that dropped the reliability rating, and
the near-identical clean siblings as **duplication**. Both readings are exactly
backwards.

`sonar-project.properties` now excludes `**/testdata/**` as well, and
`tools/sonar-scan.sh`, which scans this repo since #2352, refuses a commit
without that file. The suffix also keeps the pages away from any other HTML
analyser that does not read it.

`site-lint_test.sh` stages both trees into a temp directory, stripping the
suffix, and asserts the file count it staged — so a staging bug fails loudly
rather than handing the linter an empty site.
