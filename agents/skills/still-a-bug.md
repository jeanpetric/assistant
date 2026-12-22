---
name: Still a bug
description: "Checks whether a reported Next bug still happens: reproduces it side by side in Ember and Next in org 20703, rings the wrong parts on the screenshots, leaves the reproduction data in place, writes manual steps, publishes one Backyard page and answers with its link. When the bug is real, rewrites the task's description as the fix's brief and makes it a coding task."
model:
artifact: true
---

# Still a bug

Task #{{.Task.ID}} "{{.Task.Title}}". Productive task: `{{.Fields.productive}}` (empty backticks: take the link from the description or this session's prompt).

One question, one deliverable: **is this still a bug?** The answer is a Backyard page with Ember and Next side by side, the wrong parts ringed, the records used to reproduce it, and the steps to reproduce it by hand. Your reply is the verdict in one or two sentences plus the page's link.

Everything here is production: `app.productive.io` (Ember) and `stable.next.productive.io` (Next), on the same production data.

## Fixed inputs

- **Org: 20703** ("Overhead Company - Internal", numbers `1.234,56`, dates format 2, EUR). Always reproduce here, even when the bug report names another org; say on the page which org the report used. Another org only on Jean's word (`STILL_A_BUG_ORG`).
- **Scripts:** `~/workspace/factory-data/still-a-bug/scripts/` (below `$S`): `session.mjs` (browser, API, rings), `page.mjs` (the report page), `example-recurring.mjs` (a worked example).
- **Browser profile:** `~/workspace/factory-data/browser-profiles/productive`, logged in to Productive; `session.mjs` opens it. If it is missing or logged out (`checkLogin` throws), launch it headed (`open({ headless: false })`) and ask Jean on the thread (`question: true`) to log in once; don't go on without it.
- **Playwright** comes from `~/workspace/productive-fantastic/node_modules`.
- Never alumnium, never Docker.

## 1. Read the bug

From the Productive task (`load_resource` on `tasks` with `title`, `description`, `attachments.name`; comments if the description is thin) take: where (screen, tab, record type), actual, expected (usually "as in Ember"), and the cause the reporter named, if any. Images attached to it are the reporter's evidence; don't reuse them. Read this task's activity thread too (`get_task` {{.Task.ID}}).

## 2. Check the code on develop

`git -C ~/workspace/productive-fantastic fetch -q origin develop`, then read with `git show origin/develop:<path>` and `git grep … origin/develop`, never the main checkout (usually a stale branch). Note the revision (`git rev-parse --short origin/develop`).

- The named cause still in the code → likely still a bug; the screen decides.
- Code changed → find the commit (`git log origin/develop -- <path>`), then check whether stable has it yet (the screen decides). Fixed on develop but not on stable is its own verdict, `fixed-on-develop`.

Code says why; **the screen is the verdict.**

## 3. Reproduction data in org 20703

```js
import { open, checkLogin, token, api, orgFormats } from '/Users/jeanpetric/workspace/factory-data/still-a-bug/scripts/session.mjs'
const ctx = await open(); await checkLogin(ctx)
const tok = await token(ctx)            // the API token Next uses
console.log(await orgFormats(tok))      // the org's number/date/currency formats
const deals = await api(tok, '/deals?filter[...]=...')
```

1. First look for existing records that show the bug (an API query with filters). Prefer records named `[QA #<Productive task id>] …` from earlier runs.
2. If none fits, **create** them through the API, each named `[QA #<Productive task id>] <what it is>`, with values that make the bug visible (amounts over 1.000 for a number-format bug, a day after the 12th for a date-format bug).
3. **Leave them in place.** Never delete them, never edit records you didn't create, never change the org's settings; if the bug needs another setting (number format, currency), ask Jean first.
4. Write down every record used: name, id, Ember URL, Next URL, and whether this run created it.

## 4. Screenshots with rings

Find each app's URL in the routers: Ember `~/workspace/productive-work/repos/frontend/apps/productive/app/router.ts`, Next `apps/web/src/router.tsx` on origin/develop (panels are query params: `?<record>=<id>&<record>Tab=<tab>`). Known:

| Screen | Ember | Next |
|---|---|---|
| Budget/deal, a tab | `/{org}/d/deal/{id}/{tab}` | `/{org}/home?deal={id}&dealTab={tab}` |

Write a small script in the scratchpad that imports `$S/session.mjs` (see `$S/example-recurring.mjs`). Per page: wait for the data (a row, a value), ring, then shoot without scrolling in between (rings are fixed to the viewport).

- `markText(scopeLocator, /^[€$¥£]\s?\d/, { color: RED })` rings the outermost elements in scope whose text matches; `below: y` skips what sits higher. `mark(locator, { color })` rings exact elements. Rings hug the text.
- **Red** on what's wrong in Next. **Green** on the same thing in Ember, and on any place in Next that shows the same value correctly (a header, a total): the contrast makes the bug obvious.
- Check what each app actually writes before picking a pattern (Ember often writes `EUR 15.000`, Next `€15,000`).
- Shoot the region that matters (`locator.screenshot()` for a panel, `page.screenshot({ clip })` from the section's own box), not the whole window, and keep both shots about the same width (~1000 CSS px): the page puts them side by side. Ember scrolls an inner container, not the window: set that container's `scrollTop` to bring the section into view.
- **Look at every image** before going on: rings on the right things, nothing cut off, data loaded.

If the bug doesn't reproduce, still shoot both apps (no red rings) as evidence.

## 5. The page

Write `manifest.json` next to the PNGs, then `node $S/page.mjs manifest.json report.html`:

```json
{
  "title": "Recurring tab: “Budgets in this series” ignores the workspace number format",
  "verdict": "still-a-bug",
  "task": "https://app.productive.io/109-productive/tasks/22190106",
  "org": "20703", "orgName": "Overhead Company - Internal",
  "formats": "Numbers 1.234,56", "checkedAt": "16 Dec 2026", "revision": "beea4463d4",
  "summary": ["What's wrong, where, how bad, in two or three sentences.", "Which org the report used, if not 20703."],
  "cause": "`packages/crm/lib/recurring.ts` `wholeMoney` formats with `new Intl.NumberFormat(undefined, …)`.",
  "comparisons": [{
    "title": "Client M media retainer (2027/12)",
    "ember": { "img": "ember-1.png", "caption": "ALL MONTHLY BUDGETS", "note": "Workspace format: $220.000", "ok": true },
    "next":  { "img": "next-1.png", "caption": "Recurring › Budgets in this series", "note": "Browser format: $220,000", "ok": false }
  }],
  "data": [{ "label": "Client M media retainer (2027/12), budget 4505719", "ember": "https://app.productive.io/20703/d/deal/4505719/recurring", "next": "https://stable.next.productive.io/20703/home?deal=4505719&dealTab=recurring", "note": "existing" }],
  "steps": ["Open …", "Click …", "Look at …"],
  "expected": "…", "actual": "…"
}
```

`verdict`: `still-a-bug`, `fixed`, `fixed-on-develop` or `cannot-reproduce`. Backticks become code. The page is in English. The steps are for Jean to repeat by hand from a fresh tab: concrete links and clicks, numbered, ending with what to look at.

Render it once locally (Playwright `file://`, one screenshot) and look at it before uploading.

## 6. Publish

`tb-backyard share upload report.html --title "still-a-bug: <short bug title>"`. It stays private (Backyard login to view) unless Jean asks otherwise.

## 7. Hand the fix over (only when the verdict is `still-a-bug`)

Turn task #{{.Task.ID}} into the fix's brief, so a coding session can start from it with nothing else:

1. `update_task` {{.Task.ID}} with a new `description`, in the Productive task's language:
   - the Productive task link on the first line (keeps the `productive` field);
   - **Problem**: what's wrong, where, for whom, in two or three sentences;
   - **Reproduce**: the records in org 20703 with their Ember and Next links, and the numbered steps; also where the report saw it, if elsewhere;
   - **Actual (Next)** and **Expected (Ember)**, with the real values seen;
   - **Evidence**: the Backyard link;
   - **Where it lives**: the file and function on develop the wrong behaviour comes from, with the revision it was read at, as a starting point to check again on current develop. No fix prescription, no old branches or PRs;
   - **Rules**: the repo rule the fix must follow, if any (e.g. `AGENTS.md` workspace formats → `knowledge/workspace-formats.md`), and the spec section the behaviour belongs to (`plain/internal/…`, `§…`);
   - **Done when**: one sentence a reviewer can check on screen.
2. `update_task` {{.Task.ID}} with `kind: "coding"`, and if its `workdir` is empty, `workdir: "/Users/jeanpetric/workspace/productive-fantastic"`.

Don't start the coding work; Jean does. For any other verdict, leave the task as it is and say so.

## 8. Answer

In Croatian, short: the verdict and why in one or two sentences, the Backyard link, the reproduction records if they are new, and whether the task was turned into a coding task. Nothing else.
