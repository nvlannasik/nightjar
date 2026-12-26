package incidents

// CauseRef is a cause as a page shows it.
type CauseRef struct {
	ID    int64
	Label string
}

// causeJoin gives every row the headline and the cause people read: its own, or its parent's for an alert merged
// into another incident (one level, as the merge makes it; a child never has its own). Columns: hc.hl, hc.cid,
// hc.clabel. They are named apart because the list's predicate reads incidents' columns unqualified.
const causeJoin = `LEFT JOIN LATERAL (
        SELECT CASE WHEN incidents.parent_id IS NULL THEN incidents.headline ELSE ph.headline END AS hl, ec.id AS cid, ec.label AS clabel
          FROM (SELECT 1) one
          LEFT JOIN incidents ph ON ph.id = incidents.parent_id
          LEFT JOIN causes ec ON ec.id = CASE WHEN incidents.parent_id IS NULL THEN incidents.cause_id ELSE ph.cause_id END) hc ON true`

// CauseJoin is causeJoin for a reader in another package (the postmortems list): the table it follows must be
// named `incidents`, and its headline is HeadlineCol.
const CauseJoin = causeJoin

// HeadlineCol is the headline column of CauseJoin.
const HeadlineCol = "hc.hl"

// causeCols is hc as the headline and the two halves of the cause.
const causeCols = `hc.hl, hc.cid, hc.clabel`

// causeOthersCol is how many OTHER top-level incidents of the last 30 days share the cause (NULL without one). The
// incident itself, or its parent for a child, is left out; siblings are children and are not top-level.
const causeOthersCol = `CASE WHEN hc.cid IS NULL THEN NULL ELSE (SELECT count(*)::int FROM incidents o
        WHERE o.cause_id = hc.cid AND o.parent_id IS NULL AND o.rca NOT LIKE 'Merged into%'
          AND o.created_at > now() - interval '30 days' AND o.id <> COALESCE(incidents.parent_id, incidents.id)) END`

func causeOf(id *int64, label *string) *CauseRef {
	if id == nil || label == nil {
		return nil
	}
	return &CauseRef{ID: *id, Label: *label}
}
