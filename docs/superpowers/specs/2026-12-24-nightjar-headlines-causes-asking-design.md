# Nightjar: a headline, a cause and a way to ask

Date: 2026-12-24. Follows `2026-12-24-nightjar-dashboard-look-design.md`: three things its pages were drawn with and the agent did not have. The owner allowed all three on the same day.

## 1. Why

- An incident is called by its alert's name: "Kubernetes pod crash looping in shop". The person who opens the page wants "orders-api runs out of memory every few minutes".
- Fourteen incidents of one night are one failing machine. The Overview can say which alert fires most, not what is behind them.
- A question about an incident means leaving the page for Slack.

**What would make it a failure even if it works:** a headline that names something the investigation never saw; two different failures filed under one cause because their names look alike; a question that reaches Slack in somebody else's name, or a chat that knows less than the thread beside it.

## 2. A headline and a cause

| Approach | What it trades off |
|---|---|
| Ask for both in the analysis itself | One call fewer, but it changes the prompt of every investigation and the parser of its answer, and needs the benchmark before every change. |
| **One small call after the analysis is stored** (picked) | One more cheap call per incident. The investigation stays as it is; when the call fails the page falls back to the alert's name. |
| Rules over the text | Free, and wrong in the interesting cases. |

**The call.** After everything else that follows a stored analysis, on the light lane (heavy when that fails, as the router does), without tools, under its own time limit, tracked and accounted like the others. In: the alert's name, namespace and cluster, the analysis' short summary and root cause (cut to 4,000 characters), and the causes of the last 30 days, at most 20, with their numbers. Out, as JSON: `{"headline": "...", "cause": {"id": 7} | {"label": "..."} | null}`.

**What is kept.** The headline: one sentence without a full stop, at most 80 characters, no markup. The cause: a number that was offered, or a new label of at most 60 characters; the same words as an existing label, in any case of letters, are that one. Null when the analysis reached no conclusion, or says its confidence is low. **A name that does not occur in the analysis or the labels is refused** (the headline, or the new label, is then left out): every word of it that looks like an identifier (a dash, a dot, a slash, a digit or a capital inside) has to be found there. Nothing else in the agent reads these two values: they are for people, never an input to an investigation, a proposal or recall.

**Stored.** Migration 029: `causes(id, label, created_at)`, unique by lower-case label, and on `incidents` the nullable `headline` and `cause_id`. An alert merged into another incident has neither of its own; readers show its parent's cause. The TypeScript agent does not know the columns and is not hurt by them.

**Incidents of before** get theirs with `/app summarize --days 30` inside the pod, at most one call at a time, only for rows that have neither; `--dry-run` prints how many. Run once by hand.

**The API** answers `headline` and `cause {id, label}` (both nullable) on every incident row and on the detail; `listIncidents` takes `cause`; the Overview gains `causes`: at most five, by how many incidents of the window they are behind, each with the number of incidents and of different alerts and when it was last seen, and beside them how many incidents have none.

**The pages.** Where an incident has a headline, it is its title; the alert's name stays under it. "What keeps coming back" becomes "What is behind them" when the window has a cause with two incidents or more; the alerts stay reachable from it. A cause is a chip of the filter. In the incident's pane: "Cause", with how many others share it.

## 3. Asking from the dashboard

| Approach | What it trades off |
|---|---|
| **The question goes into the incident's Slack thread** (picked) | One conversation, whichever door it came through: the same memory, the same order of turns, the same rules. The answer comes when the turn is over, not word by word. |
| A chat of its own, streamed | Feels faster, and splits what was said about an incident over two places. |

**What happens.** A developer or an admin writes in the field on the incident's page, or under a conversation. The agent posts it in the thread as "alice asks on the dashboard:" and the text, then takes the turn exactly as if a person had mentioned it there: queue, slot, memory, answer in the thread, and an approval card when one is due. The dashboard reads the conversation again every three seconds until the agent has answered, and shows what is new.

**Limits.** Role `developer`. A thread the agent knows an incident for, or holds in memory. 4,000 characters. One open question per thread from the dashboard, ten per person in ten minutes; more is refused in words. The words that are commands in Slack (`learn`, `status`, `digest`, `postmortem`, `cluster tour`) are only words here: confirming a cause stays a matter of the thread. The text is escaped for Slack, so it can ping nobody. The person is `dashboard:<username>` wherever the agent keeps who asked. A shutdown refuses new questions and finishes what runs, as for a mention.

**The API:** `POST /threads/{ts}/messages` with `text`: 202 when the turn is queued, 404 for a thread nothing is known of, 409 `busy` while a question from the dashboard is open there, 422, 429, 503.

## 4. Left to the builder

The wording of the prompt, how the summary and root cause are cut out of the analysis (the parser the harness uses exists), the number of rows the backfill reads at once.
