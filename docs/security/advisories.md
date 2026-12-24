# Security advisories

How a fixed vulnerability in Irrlicht is made public. How to report one, and how
fast we answer, is in [SECURITY.md](../../SECURITY.md). This page starts where
that one ends.

Reviewed on 2026-12-23. This page describes how the maintainer **intends** to
work. No tool enforces it, and it has not been used yet: on that day the
repository had no published advisory
(`gh api repos/ingo-eichhorst/Irrlicht/security-advisories` returned an empty
list).

## Where fixes are announced

| Place | What it says | Who it reaches |
|---|---|---|
| [GitHub Security Advisory](https://github.com/ingo-eichhorst/Irrlicht/security/advisories) | The full record: impact, affected versions, fix, workaround, credit | Anyone who watches the repository or looks for advisories |
| CVE record | The public identifier | Vulnerability databases |
| [GitHub release](https://github.com/ingo-eichhorst/Irrlicht/releases) notes | Says at the top that the release fixes a vulnerability, with a link to the advisory | People who read what an update contains |
| [CHANGELOG.md](../../CHANGELOG.md) and the changelog page on the website | An entry under **Security** in that release, with the advisory and CVE ids | The same, later |
| Update prompt in the macOS app | The new version, with a link to its release notes | Everyone with automatic checks on, which is the default (see [secure defaults](secure-defaults.md)) |

`CHANGELOG.md` already uses a **Security** heading for dependency fixes, for
example in release 0.6.10.

## What gets an advisory

- **A vulnerability in Irrlicht's own code, or in how it is built or
  delivered**, that shipped in a release: always, whatever its severity and
  whoever found it. That includes findings of our own.
- **A vulnerability in a dependency:** an advisory only if it can be exploited
  through Irrlicht. Otherwise a changelog entry with the upstream id is enough.
- **A bug that never shipped in a release:** no advisory.

## Steps

1. **Draft.** When a report is confirmed, the maintainer opens a draft advisory
   on GitHub, or accepts the private report as one. It stays private and holds
   the affected versions, the severity as a CVSS score, and the reporter.
2. **Fix in private.** The fix is prepared in the advisory's temporary private
   fork when its content would give the problem away. No public issue, branch,
   commit message or pull request describes the vulnerability before the
   release.
3. **Request the CVE.** The maintainer requests it through GitHub from the draft
   advisory, early enough to have the id by the release. The release does not
   wait for it. A late id is added to the advisory and the changelog afterwards.
4. **Agree on the date.** The reporter hears the planned release date and checks
   the text and the credit.
5. **Release.** SECURITY.md sets the pace: a critical issue gets its own
   release, anything less serious goes into the next planned one. The release
   passes the usual security gate.
6. **Publish.** The advisory goes public on the same day, once the fixed version
   can be downloaded and the update feed offers it. The release notes and the
   changelog entry carry the advisory id.
7. **Check.** The advisory page opens without a login, names the fixed version,
   and its links work.

## Timing

| Situation | When it becomes public |
|---|---|
| Normal case | The day the fixed version is out, not before |
| The vulnerability is already public or being exploited | At once, with a workaround, even without a fix. The fix follows as its own release. |
| No fix is possible, or it takes long | On a date agreed with the reporter, with a workaround |

There is no fixed deadline. SECURITY.md promises a timeline for the fix once the
issue is understood, and the publication date follows from it.

## What an advisory says

- One sentence on what an attacker could do, and what they need for it
- Affected versions and the first fixed version
- Which part is affected: daemon, app, relay, installer or an extension
- Whether the default configuration is affected
- What to do: update, plus a workaround for people who cannot
- Severity as a CVSS score with its vector, and the CVE id
- Whether we know of any exploitation
- Credit and the date of the report

It leaves out ready-made exploit code. Details that help others find similar
bugs can follow once people have had time to update.

## Credit

Reporters are credited in the advisory and in the release notes if they want to
be, under the name they choose. Nobody is named without asking.

## Changelog entry

```markdown
**Security**
- <What was wrong, in one sentence>. Update to <version>. <Advisory id>, <CVE id>. Reported by <name>.
```

Fill in every part in angle brackets, and leave out the last sentence if the
reporter does not want to be named.
