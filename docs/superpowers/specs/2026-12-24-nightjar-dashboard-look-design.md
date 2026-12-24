# Nightjar dashboard: the look

Date: 2026-12-24. Amends `2026-12-20-nightjar-phase-4-dashboard-design.md`: §3 (the look, "Atlas") and the per-page drawings are replaced by this document. Its API, roles, sign-in and deployment stand.

## 1. Why

The dashboard went live with the TypeScript dashboard's look carried over. The owner asked for a modern look of its own, saw it drawn in five rounds and settled it:

- easy to read for the person using it, before anything else (two typefaces were refused for that reason; the owner picked Inter from five shown side by side);
- a good-looking dashboard is the priority of this work;
- dividers between the parts of a page;
- motion only where it explains a change;
- popular libraries are welcome, and the CSP may be loosened for them.

The reader is one person, often under pressure, often on a phone, often at night. Three questions decide every page: what is broken, what did the agent do, what do you need from me.

**What would make it a failure even if it works:** a page that has to be decoded; a number whose absence looks like zero; decoration that pretends to be data; a control that promises something the agent does not do.

## 2. Approaches considered

| Approach | What it trades off |
|---|---|
| **A. What needs you first** (picked) | One sentence and one picture open each page, then the thing that waits for a person. Needs the agent to say how far each incident has come. |
| B. The timeline first | Best for reading one incident, weak as a home page. |
| C. Today's look, tidied | Cheapest. Keeps cards in cards and does not answer "do you need me?". |

## 3. The language of the pages

**The night.** Every page opens on the brand's night (`#0E1526`, the same in both themes) with one sentence that has a verb: "Three incidents are open. One is waiting for you." Where there is a state to show, its picture stands on the branch the bird sits on, and the branch is the axis. The picture is always data. The bird itself appears on the Overview, at sign-in and in a view with nothing to show; its eye is closed while nothing is open.

**Below the night** the page is plain: sections one under the other on one sheet, no cards. A divider runs edge to edge between two sections, inside the margin between two rows, upright between two columns. A block with its own ground gets no divider.

**Colour** speaks by job. `twilight` moves around: links, the current page, the agent at work. `amber` means a person has to decide, in one block at most. `ember` is critical or failed. `leaf` is a fix that was checked and held. Everything else is ink on the sheet. Dark is chosen by hand, and there only the button of the amber block is amber.

**Type.** Inter with its optical size, 16px for reading, 15px for names and controls, 14px the smallest (13px only for the phone's tabs and a badge). JetBrains Mono for what is copied. Space Grotesk stays in the wordmark, as an outline.

**How far an incident has come** is one small track in every list: fired, cause, fix, checked. The words stand beside it.

**Motion**, CSS only: a colour under the pointer (120 ms), a panel that opens (220 ms), a row that changed by itself (its ground fades out in 1.6 s), the decision block that changes state, the ring of a running check, the placeholders of a page that loads. Page changes, numbers and charts stand still. With reduced motion everything does.

**States.** Loading, nothing to show, normal, old data, failed, and not allowed all look different. Zero and "could not be read" never look the same.

The values live in `nightjar-dashboard/src/styles/tokens.css`, the drawing in the five files beside it. They were written with the design and compared with it page by page; a new part is added there, in the same manner, and never as a one-off.

## 4. What each page shows

Every page: a head with the breadcrumb, how fresh the data is ("Updated 12 seconds ago", or "Could not refresh, this is from 6 minutes ago"), and the controls that govern the whole page.

**Overview** (`/`). The sentence counts the open incidents and those that wait. The picture is the window's incidents per hour or day, one block each, critical, warning and lower from the branch up; a column leads to its incidents. Then the oldest proposal that waits for approval, as the amber block; then the other open incidents (five at most, and a link to the rest). Four facts with the way each one went: resolved, time to resolve, fixes that held, model cost (tokens, when no backend has a price). Two columns: what keeps coming back, and what was resolved last with how it ended. Last, what each backend used.
When nothing is open: "All quiet. Nothing is open.", the bird asleep, and no amber anywhere.

**Incidents** (`/incidents`). The filter is one field with chips: free text, namespace, severity, alert, dates, verdict, cluster. It suggests what the typed text can mean. Open, resolved or all. The list is grouped by day. From 1200px a pane beside it previews the row under the pointer or the focus.

**An incident** (`/incidents/:id`). Its name in words, its first sentence, and its way along the branch: fired, cause found, each fix that was tried, checked, resolved. Then, only where one applies, the decision block: needs you, checking, held, did not hold. The analysis, section by section, as the agent wrote it. What happened, one list in time: changes, the alert, the cause, fixes, checks, replies, the end. Beside it the facts, the alerts that fired with it, and the way to everything else: the Slack thread, the trace, the postmortem draft. For developers, what the harness did.

**Deciding about a fix.** An admin approves or rejects a proposal on the incident's page; the owner allowed it on 2026-12-24. Approve asks once more and shows what will run, on which cluster, with the exact parameters. Everybody else gets the way to the Slack thread, where the approvers' list goes on deciding. The Overview and the preview only lead to the incident ("Review the fix"). See §5.5 for what the agent does with it.

**Postmortems, a draft, Digests, Users, Account, the errors** keep what they do today, in the new parts. A draft has its facts and its contents beside it. Digests has the days beside the day. Disabling, enabling, the role and a new password are in each user's menu.

**Finder** (Ctrl K, ⌘K, or the field in the sidebar): the pages the role may open, the open incidents, any incident by its text, the theme, signing out.

**On a phone** the night reaches up behind the bar, four destinations are at the bottom (Overview, Incidents, Hosts once it exists, More), the way hangs down, and a table becomes a list with each value under its column's name.

## 5. What the API has to say and do as well

1. **How far an incident is**, on every row and on the detail: `progress { stage, until }`. The stage is computed in SQL from the last remediation, its check, the feedback and `resolved_at`, never by the page.

   | `stage` | When | `until` |
   |---|---|---|
   | `needs_you` | open, the last remediation is `proposed` and its approval window has not passed | the end of the window |
   | `applying` | open, `executing` | |
   | `checking` | open, `succeeded`, its check has not concluded | the check's `due_at`; null while a pull request waits to be merged |
   | `not_held` | open, `failed`, or the verdict is `unchanged` or `worse` | |
   | `held` | open, the verdict is `recovered` | |
   | `no_fix` | open, none of the above (none proposed, rejected, expired, no verdict) | |
   | `merged` | it has a parent | |
   | `fixed_by_agent` | resolved, a remediation's verdict is `recovered` | |
   | `fixed_by_person` | resolved, feedback with outcome `resolved` names an action | |
   | `after_fix` | resolved, a remediation `succeeded`, and no check says it recovered: nobody may call that fixed | |
   | `cleared` | resolved, none of the three | |

2. **The Overview's series**: each bucket with its critical, warning and lower incidents, how many of them are resolved, their mean time to resolve, how many checks concluded and how many recovered, the tokens, and the cost (null when no backend in it has a price).
3. **Free text** on the incident list, `q`: the alert, the namespace and the analysis.
4. **A week of each host's lowest free memory** in the host lists, 28 values of six hours, null where nothing was reported.

5. **A decision from the dashboard**, `POST /remediations/{id}/decision` with `approve` or `reject`, for the role `admin` only. It is the same path as a click in Slack, with another door: the row is claimed atomically before the answer, so a second decision, wherever it comes from, is refused (`already_decided`) and a late one too (`expired`); the write runs after the answer, survives a shutdown the way a click's does, and is checked the same way. The Slack card changes as if it had been clicked there, so nobody finds live buttons on a decided fix, and the thread says who decided. The decider is stored as `dashboard:<username>`, which cannot be a Slack id, is never sent to Slack as one, and is shown as the username. The People page counts the dashboard's admins among those who may approve.

A short headline written by the agent for each incident would replace "Kubernetes api server down in shop", which the page makes out of the alert's name. It changes the prompt and needs the benchmark, so it is not part of this work.

## 6. Libraries

| For | Library |
|---|---|
| Dialogs, menus, tooltips | Base UI (`@base-ui/react`), dressed in our parts the way shadcn/ui does it |
| The finder and the filter's suggestions | `cmdk` |
| Icons | `lucide-react`, under our own names; the bird, the eye and the severity bars are ours |
| Typefaces | `@fontsource-variable/inter`, `@fontsource-variable/jetbrains-mono`, self-hosted |
| The two maps (phase 4c) | `@xyflow/react`, `@dagrejs/dagre`, in their own chunk |

The small charts are our own SVG and HTML. A chart library would add more than the rest of the app for three lines and a row of blocks.

**The CSP** becomes `style-src 'self' 'unsafe-inline'` (the owner's decision). `script-src 'self'` stays: it blocks none of these libraries, and the pages show text that a model and the logs wrote.

## 7. Left to the builder

File layout inside `src/ui` and `src/pages`, the wording of a tooltip, how a suggestion list is ordered, and anything a test can settle. A change to a colour, a size, a sentence in §4 or a stage in §5 is not.
