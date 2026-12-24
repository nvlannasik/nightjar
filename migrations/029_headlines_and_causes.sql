-- A headline a person would say and a cause several incidents can share (Go-only; nothing but people reads them).
-- Additive: nullable columns without a default, so an older agent that writes incidents keeps working.
CREATE TABLE causes (
  id         bigserial PRIMARY KEY,
  label      text NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX causes_label_lower ON causes (lower(label));

ALTER TABLE incidents ADD COLUMN headline text;
ALTER TABLE incidents ADD COLUMN cause_id bigint REFERENCES causes(id);
CREATE INDEX incidents_cause_id ON incidents (cause_id) WHERE cause_id IS NOT NULL;
