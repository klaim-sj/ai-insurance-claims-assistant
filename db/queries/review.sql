-- Tahap 7: keputusan petugas atas temuan.

-- name: GetFindingForUpdate :one
-- Disaring per klaim agar temuan klaim lain tidak dapat dipakai lewat ID.
SELECT * FROM validation_findings WHERE id = $1 AND claim_id = $2 FOR UPDATE;

-- name: InsertReviewDecision :one
INSERT INTO review_decisions (finding_id, reviewer_id, decision, reason_code, note, correction_json,
                              ai_analysis_id, ai_suggestion_followed)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: SetFindingStatus :exec
-- Status mengikuti keputusan terakhir (dipanggil bersama InsertReviewDecision).
UPDATE validation_findings SET status = sqlc.arg(status), resolved_at = NULL WHERE id = sqlc.arg(id);

-- name: GetLastReviewDecision :one
SELECT rd.id, rd.decision, u.role AS reviewer_role
FROM review_decisions rd
JOIN users u ON u.id = rd.reviewer_id
WHERE rd.finding_id = $1
ORDER BY rd.id DESC
LIMIT 1;

-- name: ListClaimReviewDecisions :many
SELECT rd.*, u.name AS reviewer_name, u.role AS reviewer_role
FROM review_decisions rd
JOIN validation_findings f ON f.id = rd.finding_id
JOIN users u ON u.id = rd.reviewer_id
WHERE f.claim_id = $1
ORDER BY rd.id;

-- name: ListFieldCorrections :many
-- Koreksi terakhir per (dokumen, field). Tetap berlaku setelah OCR ulang.
SELECT DISTINCT ON ((rd.correction_json ->> 'document_id')::bigint, rd.correction_json ->> 'field')
       (rd.correction_json ->> 'document_id')::bigint AS document_id,
       (rd.correction_json ->> 'field')::text AS field_key,
       (rd.correction_json ->> 'corrected')::text AS corrected,
       rd.reason_code, rd.reviewed_at, u.name AS reviewer_name
FROM review_decisions rd
JOIN validation_findings f ON f.id = rd.finding_id
JOIN users u ON u.id = rd.reviewer_id
WHERE f.claim_id = $1 AND rd.decision = 'correct'
ORDER BY (rd.correction_json ->> 'document_id')::bigint, rd.correction_json ->> 'field', rd.id DESC;

-- name: GetExtractedFieldByKey :one
SELECT * FROM extracted_fields WHERE document_id = $1 AND field_key = $2;

-- name: GetClaimAIAnalysis :one
SELECT * FROM ai_analyses WHERE id = $1 AND claim_id = $2 AND status = 'completed';

-- name: CountUnreviewedFindings :one
-- Temuan yang menghalangi "Tandai sudah ditinjau".
SELECT count(*) FILTER (WHERE status = 'open') AS open,
       count(*) FILTER (WHERE status = 'escalated') AS escalated
FROM validation_findings WHERE claim_id = $1;

-- name: ListEscalations :many
-- Antrean "Perlu pendapat supervisor", yang terlama lebih dulu.
SELECT f.id AS finding_id, f.claim_id, f.finding_code, f.severity, f.message,
       c.claim_number, a.name AS assignee_name,
       rd.reason_code, rd.note, rd.reviewed_at AS escalated_at, u.name AS escalated_by
FROM validation_findings f
JOIN claims c ON c.id = f.claim_id
LEFT JOIN users a ON a.id = c.assigned_to
JOIN LATERAL (
    SELECT * FROM review_decisions x WHERE x.finding_id = f.id ORDER BY x.id DESC LIMIT 1
) rd ON true
JOIN users u ON u.id = rd.reviewer_id
WHERE f.status = 'escalated' AND c.status <> 'closed'
ORDER BY rd.reviewed_at, f.id
LIMIT $1;

-- name: MetricCorrectionsByField :many
-- Human correction rate per field. Penyebut: field yang nilainya terbaca
-- atau diisi lewat koreksi, pada dokumen selesai diproses milik klaim yang
-- pernah ditandai sudah ditinjau. Field yang memang tidak ada di dokumen
-- (not_found tanpa koreksi) tidak dihitung agar rasio tidak mengecil.
WITH reviewed AS (
    SELECT DISTINCT claim_id FROM claim_status_histories WHERE new_status = 'reviewed'
), corrected AS (
    SELECT DISTINCT (rd.correction_json ->> 'document_id')::bigint AS document_id,
                    rd.correction_json ->> 'field' AS field_key
    FROM review_decisions rd WHERE rd.decision = 'correct'
)
SELECT ef.field_key, count(*) AS extracted, count(k.field_key) AS corrected
FROM extracted_fields ef
JOIN claim_documents d ON d.id = ef.document_id AND d.processing_status = 'completed'
JOIN reviewed r ON r.claim_id = d.claim_id
LEFT JOIN corrected k ON k.document_id = ef.document_id AND k.field_key = ef.field_key
WHERE ef.field_value IS NOT NULL OR k.field_key IS NOT NULL
GROUP BY ef.field_key
ORDER BY ef.field_key;

-- name: MetricDecisionsByCode :many
-- Seluruh keputusan (termasuk riwayat): temuan yang dieskalasi lalu
-- diputuskan supervisor dihitung pada kedua keputusan.
SELECT f.finding_code,
       count(*) FILTER (WHERE rd.decision = 'accept') AS accepted,
       count(*) FILTER (WHERE rd.decision = 'correct') AS corrected,
       count(*) FILTER (WHERE rd.decision = 'dismiss') AS dismissed,
       count(*) FILTER (WHERE rd.decision = 'escalate') AS escalated,
       count(*) AS total
FROM review_decisions rd
JOIN validation_findings f ON f.id = rd.finding_id
GROUP BY f.finding_code
ORDER BY f.finding_code;

-- name: MetricAISuggestions :many
SELECT rd.decision, rd.reason_code,
       count(*) FILTER (WHERE rd.ai_suggestion_followed) AS followed,
       count(*) FILTER (WHERE NOT rd.ai_suggestion_followed) AS replaced
FROM review_decisions rd
WHERE rd.ai_analysis_id IS NOT NULL
GROUP BY rd.decision, rd.reason_code
ORDER BY rd.decision, rd.reason_code;

-- name: IsValidationCurrent :one
-- Validasi pernah selesai untuk klaim ini, dan tidak ada dokumen yang selesai
-- diproses sesudahnya. Tanpa ini, klaim yang belum pernah divalidasi tampak
-- "tanpa temuan".
SELECT EXISTS (
    SELECT 1 FROM audit_logs a
    WHERE a.entity_type = 'claim' AND a.entity_id = sqlc.arg(claim_id)::bigint AND a.action = 'validation_run_completed'
      AND a.created_at >= COALESCE((SELECT max(d.processed_at) FROM claim_documents d WHERE d.claim_id = sqlc.arg(claim_id)::bigint), '-infinity')
) AS current;
