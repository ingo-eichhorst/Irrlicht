# irrlicht.io SEO: open points

What is left of an SEO audit of `site/` from 2026-04-10, checked against the files
in `site/` on 2027-01-01. These are suggestions, not decided work. The audit with
its scores and a code snippet for each point is in the Git history:
`git show 9bf6c025b:site/ACTION-PLAN.md` and
`git show 9bf6c025b:site/FULL-AUDIT-REPORT.md`. Its line numbers and its passages on
visitor statistics are out of date.

## Search engines and link previews

| ID | Open point | Where |
|---|---|---|
| AC2 | The homepage's `BreadcrumbList` says Home > Documentation. It should be Home alone, or go | `index.html` |
| AC3 | `/landscape/` is missing, and so is `/landscape/compare/`, which is newer than the audit | `sitemap.xml`, `llms.txt` |
| AH2 | No `og:image`, and no large Twitter card | every page |
| AH3 | The `h1` is the brand name alone, without what the app is | `index.html` |
| AH6 | The structured data says `https://irrlicht.io`, the canonical link ends in a slash | `index.html` |
| AH7 | The structured data blocks have no `@id`, so nothing links them | `index.html` |
| AH8 | The footer does not name the author | `index.html` |
| AM1 | No structured data | `docs/*.html` |
| AM3 | Some `h2` headings carry no search term ("Everything you need, nothing you don't") | `index.html` |
| AM6, AM7 | No Twitter tags and no `og:site_name` | `landscape/` |
| AM8 | `SoftwareApplication` lacks `screenshot`, dates, `applicationSubCategory` and `softwareRequirements` | `index.html` |
| S7 | The organization's `logo` is a bare URL, not an `ImageObject` with its size | `index.html` |
| AL1 | No IndexNow call on deploy | `pages.yml` |
| AL5 | No `rel="me"` link to the author | `index.html` |
| AL6 | No `<changefreq>` | `sitemap.xml` |
| AL9 | `sameAs` names only GitHub | `index.html` |

## AI search

| ID | Open point | Where |
|---|---|---|
| AM2 | No questions and answers | `index.html` |
| AM4 | No `llms-full.txt` with the text of the docs | `site/` |
| AM5 | Nothing says that this is not the Irrlicht 3D engine | `llms.txt`, `index.html` |
| AL3 | No rules that name the AI crawlers. The general rule allows them all | `robots.txt` |
| AL4 | No `<link rel="alternate">` to `llms.txt` | `index.html` |

## Readers

| ID | Open point | Where |
|---|---|---|
| AM9 | No troubleshooting, no link to the section in `installation.html`, and no word on what context pressure means | `docs/quickstart.html` |
| AL2 | No 404 page of our own | `site/` |
| P4 | The web fonts have no `size-adjust`, so text can jump while they load | `assets/fonts/fonts.css` |
| P7 | `dmg-background.tiff` (1 MB) is published, but only the release build needs it. `.claude/skills/ir:release/SKILL.md` names its path | `assets/` |

## Done or outdated

- AC1, P6: the hero image is AVIF with a preload hint, and the two unused images are gone.
- AH1: the fonts come from our own site, not from Google.
- AH4, AH5: the analytics service these were about is no longer used (#2357).
- AM10: the changelog is filled.
- AL7: the hero animation stops while the tab is hidden.
- AL8: the homepage has a demo video.
