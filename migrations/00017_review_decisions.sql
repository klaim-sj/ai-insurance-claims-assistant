-- +goose Up
-- Tahap 7: keputusan petugas atas temuan. Keputusan menyangkut TEMUAN
-- (bahan tinjauan), bukan manfaat atau kelayakan klaim.

ALTER TABLE validation_findings DROP CONSTRAINT validation_findings_status_check;
ALTER TABLE validation_findings ADD CONSTRAINT validation_findings_status_check
    CHECK (status IN ('open', 'escalated', 'accepted', 'dismissed', 'resolved'));

CREATE TABLE review_decisions (
    id                     BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    finding_id             BIGINT      NOT NULL REFERENCES validation_findings (id) ON DELETE RESTRICT,
    reviewer_id            BIGINT      NOT NULL REFERENCES users (id) ON DELETE RESTRICT,
    decision               TEXT        NOT NULL CHECK (decision IN ('accept', 'correct', 'dismiss', 'escalate')),
    -- Daftar kode ada di internal/review/reasons.go (satu tempat).
    reason_code            TEXT        NOT NULL CHECK (reason_code ~ '^[a-z_]{3,64}$'),
    note                   TEXT CHECK (note IS NULL OR (char_length(note) BETWEEN 1 AND 280
                                       AND note !~ '(^|[^0-9])[0-9]{16}($|[^0-9])')),
    -- {document_id, field, original, original_status, corrected}. Nilai asli
    -- hasil OCR juga tetap ada di extracted_fields; NIK hanya tersamar.
    correction_json        JSONB CHECK (correction_json IS NULL OR (
                               jsonb_typeof(correction_json) = 'object'
                               AND correction_json::text !~ '(^|[^0-9])[0-9]{16}($|[^0-9])'
                               AND correction_json ->> 'document_id' IS NOT NULL
                               AND correction_json ->> 'field' IS NOT NULL
                               AND correction_json ->> 'corrected' IS NOT NULL
                               AND (correction_json ->> 'field' <> 'nik'
                                    OR correction_json ->> 'corrected' ~ '^[0-9]{4}\*{8}[0-9]{4}$'))),
    -- Saran AI yang tampil saat keputusan dibuat dan apakah petugas
    -- menyatakan mengikutinya (NULL bila tidak ada saran).
    ai_analysis_id         BIGINT REFERENCES ai_analyses (id) ON DELETE RESTRICT,
    ai_suggestion_followed BOOLEAN,
    reviewed_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((decision = 'correct') = (correction_json IS NOT NULL)),
    CHECK ((ai_analysis_id IS NULL) = (ai_suggestion_followed IS NULL))
);

CREATE INDEX review_decisions_finding_idx ON review_decisions (finding_id, id DESC);
CREATE INDEX review_decisions_reviewer_idx ON review_decisions (reviewer_id);
CREATE INDEX validation_findings_escalated_idx ON validation_findings (claim_id) WHERE status = 'escalated';

-- Riwayat keputusan append-only: UPDATE dan DELETE ditolak.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION review_decisions_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'review_decisions bersifat append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER review_decisions_no_update_delete
    BEFORE UPDATE OR DELETE ON review_decisions
    FOR EACH ROW EXECUTE FUNCTION review_decisions_append_only();

-- +goose Down
DROP TABLE IF EXISTS review_decisions;
DROP FUNCTION IF EXISTS review_decisions_append_only();
DROP INDEX IF EXISTS validation_findings_escalated_idx;
-- Status Tahap 7 tidak dikenal skema lama: kembali perlu ditinjau.
UPDATE validation_findings SET status = 'open' WHERE status IN ('accepted', 'escalated');
ALTER TABLE validation_findings DROP CONSTRAINT validation_findings_status_check;
ALTER TABLE validation_findings ADD CONSTRAINT validation_findings_status_check
    CHECK (status IN ('open', 'resolved', 'dismissed'));
