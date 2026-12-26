package remediation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// CardOf is where a card was posted: a VM's report on an approved restart goes to that thread.
func (s *Store) CardOf(ctx context.Context, id int64) (channel, threadTS string, ok bool, err error) {
	if s.pool == nil {
		return "", "", false, nil
	}
	var ch, th *string
	err = s.pool.QueryRow(ctx, `SELECT card_channel, card_thread_ts FROM remediations WHERE id = $1`, id).Scan(&ch, &th)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil || deref(ch) == "" || deref(th) == "" {
		return "", "", false, err
	}
	return *ch, *th, true, nil
}

// Place is where to say something about a fix: its card's channel, message and thread, else the incident's
// thread (no message to change, so ts is ""), else nothing. The dashboard shows a decision there.
func (s *Store) Place(ctx context.Context, id int64) (channel, ts, thread string, err error) {
	if s.pool == nil {
		return "", "", "", nil
	}
	var cc, ct, cth, ic, ith *string
	err = s.pool.QueryRow(ctx,
		`SELECT r.card_channel, r.card_ts, r.card_thread_ts, i.channel, i.thread_ts
		   FROM remediations r LEFT JOIN incidents i ON i.id = r.incident_id WHERE r.id = $1`, id).Scan(&cc, &ct, &cth, &ic, &ith)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	if deref(cc) != "" && deref(ct) != "" {
		return *cc, *ct, deref(cth), nil
	}
	return deref(ic), "", deref(ith), nil
}

// RecordCard remembers where the card was posted, so ExpireStale can close the message and tell the thread.
func (s *Store) RecordCard(ctx context.Context, id int64, channel, ts, threadTS string) {
	if s.pool == nil {
		return
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE remediations SET card_channel = $2, card_ts = $3, card_thread_ts = $4 WHERE id = $1`, id, channel, ts, threadTS); err != nil {
		slog.Error("[remediation] could not record the card message", "id", id, "error", err)
	}
}

// ExpiredCard is a card closed by ExpireStale and where its message is (empty when it was never recorded).
type ExpiredCard struct {
	ID                    int64
	Channel, TS, ThreadTS string
	Summary               string
}

// ExpireStale closes out every card whose approval window has passed and says where its message is.
// ClaimForExecution expires a card when somebody finally clicks it, which is the card that does NOT
// need expiring. The ones that matter are the ones nobody touched: they keep an Approve button that now
// refuses, and they block every later proposal for the same target. ONE UPDATE, so under multi-pod
// delivery exactly one replica gets each row and posts one message about it.
func (s *Store) ExpireStale(ctx context.Context) []ExpiredCard {
	if s.pool == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx,
		`UPDATE remediations
            SET status = 'rejected', result = 'expired (approval window passed)'
          WHERE status = 'proposed' AND created_at <= now() - interval '`+expiry+`'
      RETURNING id, card_channel, card_ts, card_thread_ts, coalesce(params->>'summary', action) AS summary`)
	if err != nil {
		slog.Error("[remediation] expiry sweep failed", "error", err)
		return nil
	}
	defer rows.Close()
	var out []ExpiredCard
	for rows.Next() {
		var c ExpiredCard
		var ch, ts, th *string
		if err := rows.Scan(&c.ID, &ch, &ts, &th, &c.Summary); err != nil {
			slog.Error("[remediation] expiry sweep failed", "error", err)
			return out
		}
		c.Channel, c.TS, c.ThreadTS = deref(ch), deref(ts), deref(th)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		slog.Error("[remediation] expiry sweep failed", "error", err)
	}
	return out
}

// SaveBackup stores the manifest of an object `k8s_delete_orphan` removed, on the row that authorised it.
//
// Not in `result`: Finish truncates that column to 2000 chars, fine for a sentence and useless for a
// manifest, and a half-stored backup is worse than none because it looks like one. `params` is JSONB and
// untruncated. Merged into the existing params rather than replacing them: the tool input has to stay
// intact for the audit trail. Best effort: the caller also posts the manifest into the Slack thread.
func (s *Store) SaveBackup(ctx context.Context, id int64, manifest any) {
	if s.pool == nil {
		return
	}
	b, err := json.Marshal(manifest)
	if err == nil {
		_, err = s.pool.Exec(ctx, `UPDATE remediations SET params = params || jsonb_build_object('backupManifest', $2::jsonb) WHERE id = $1`, id, string(b))
	}
	if err != nil {
		slog.Error("[remediation] backup save failed", "id", id, "error", err)
	}
}

// OutcomeUnknown starts every stored result of a write whose end nobody saw (swept, or no answer in time).
const OutcomeUnknown = "outcome unknown — "

// SweptResult is the result a stuck 'executing' row is closed with.
const SweptResult = OutcomeUnknown + "the agent restarted while this ran; check the target before retrying"

// SweepAfter is how long a row may stay 'executing' before the sweeper calls it stuck: longer than any
// write bound (tool 45 s, GitOps 120 s, plus the 15 s cleanup and 30 s finish contexts).
const SweepAfter = 15 * time.Minute

// Swept is a stuck execution closed by SweepExecuting and where its card is (empty when never recorded).
type Swept struct {
	ID                    int64
	Channel, TS, ThreadTS string
	Summary, Cluster      string
}

// SweepExecuting fails every row that has been 'executing' for longer than olderThan: a SIGKILL past
// the grace period strands an approved write, and nothing else ever ends it. The write may or may not
// have happened, so the row says so; it is never re-run (ClaimForExecution only takes 'proposed').
// ONE UPDATE, so under several replicas exactly one gets each row and posts about it.
func (s *Store) SweepExecuting(ctx context.Context, olderThan time.Duration) ([]Swept, error) {
	if s.pool == nil {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx,
		`UPDATE remediations SET status = 'failed', result = $2
          WHERE status = 'executing' AND executed_at < now() - make_interval(secs => $1)
      RETURNING id, card_channel, card_ts, card_thread_ts, coalesce(params->>'summary', action), cluster`,
		olderThan.Seconds(), SweptResult)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Swept
	for rows.Next() {
		var w Swept
		var ch, ts, th, cl *string
		if err := rows.Scan(&w.ID, &ch, &ts, &th, &w.Summary, &cl); err != nil {
			return out, err
		}
		w.Channel, w.TS, w.ThreadTS, w.Cluster = deref(ch), deref(ts), deref(th), deref(cl)
		out = append(out, w)
	}
	return out, rows.Err()
}

// SweptLine is the text a swept card's Slack message is replaced with, and the thread note's text.
func SweptLine(w Swept) string {
	return fmt.Sprintf(":warning: *Outcome unknown* — the agent restarted while this ran: %s. Check the target before retrying; it was not re-run.", w.Summary)
}

// SweptNote is what the agent is told about a swept card.
func SweptNote(w Swept) string {
	return fmt.Sprintf("The approved change \"%s\" was cut by an agent restart while it ran: its outcome is UNKNOWN and it was NOT re-run. Do not say it succeeded or failed; the target has to be checked before it is retried.", w.Summary)
}
