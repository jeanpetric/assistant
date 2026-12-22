---
name: PM budgeting
max_rounds: 0
agents: ["@pm-lead","@pm-research","@pm-ux"]
---

Product managers for the budgeting domain (Next/Fantastic first, test org 20703).

1. **@pm-lead** takes the request (an area, e.g. budgets and forecasting) and gives @pm-research the data side and @pm-ux the app side in the thread.
2. **@pm-research** finds problems in the data (Backyard, Bugsnag, Slack, Intercom, Productive tasks), with evidence and reach, and posts them in the thread.
3. **@pm-ux** clicks through Next in org 20703 along the area's flows and checks @pm-research's problems in the app, with screenshots.
4. **@pm-lead** merges both into suggestions (problem, evidence, impact, effort, proposal) in a Claude Doc, and posts the top 3-5 and the link in the thread.
