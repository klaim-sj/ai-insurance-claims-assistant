-- Tahap 6: analisis AI.

-- name: StartAIAnalysis :one
-- Membuat atau mengambil alih baris (claim_id, input_hash) dengan lease.
-- Diambil alih hanya bila baris gagal, atau sedang berjalan oleh job yang
-- sama (percobaan ulang), atau lease-nya kedaluwarsa. Baris completed atau
-- running milik job lain yang masih aktif tidak disentuh (tidak ada baris
-- yang dikembalikan), sehingga model tidak dipanggil dua kali.
INSERT INTO ai_analyses (claim_id, status, model, prompt_version, input_hash, finding_count, attempts,
                         lease_token, lease_expires_at)
VALUES ($1, 'running', $2, $3, $4, $5, 1, sqlc.arg(lease_token)::text, now() + make_interval(secs => sqlc.arg(lease_seconds)::int))
ON CONFLICT (claim_id, input_hash) DO UPDATE
SET status = 'running', error_code = NULL, attempts = ai_analyses.attempts + 1,
    lease_token = EXCLUDED.lease_token, lease_expires_at = EXCLUDED.lease_expires_at
WHERE ai_analyses.status = 'failed'
   OR (ai_analyses.status = 'running'
       AND (ai_analyses.lease_token = EXCLUDED.lease_token OR ai_analyses.lease_expires_at IS NULL
            OR ai_analyses.lease_expires_at < now()))
RETURNING *;

-- name: MarkInterruptedAIAnalyses :many
-- Baris running yang lease-nya kedaluwarsa (worker mati/dibatalkan).
UPDATE ai_analyses
SET status = 'failed', error_code = 'AI_INTERRUPTED', lease_token = NULL, lease_expires_at = NULL
WHERE claim_id = $1 AND status = 'running' AND (lease_expires_at IS NULL OR lease_expires_at < now())
RETURNING id, claim_id, model, prompt_version;

-- name: CompleteAIAnalysis :exec
UPDATE ai_analyses
SET status = 'completed', summary = $2, output_json = $3, token_map = $4, served_model = $5,
    input_tokens = $6, output_tokens = $7, latency_ms = $8, error_code = NULL, completed_at = now(),
    lease_token = NULL, lease_expires_at = NULL
WHERE id = $1;

-- name: FailAIAnalysis :exec
UPDATE ai_analyses
SET status = 'failed', error_code = $2, served_model = $3, input_tokens = $4, output_tokens = $5, latency_ms = $6,
    lease_token = NULL, lease_expires_at = NULL
WHERE id = $1 AND status <> 'completed';

-- name: LatestAIAnalysis :one
SELECT * FROM ai_analyses WHERE claim_id = $1 ORDER BY updated_at DESC, id DESC LIMIT 1;

-- name: GetAIAnalysisByHash :one
SELECT * FROM ai_analyses WHERE claim_id = $1 AND input_hash = $2;

-- name: ListFindingsForAI :many
-- Semua temuan yang kondisinya masih terdeteksi, termasuk yang sudah
-- diputuskan petugas: keputusan tidak mengubah input AI, sehingga saran AI
-- untuk temuan lain tetap tampil selama peninjauan.
SELECT * FROM validation_findings WHERE claim_id = $1 AND status <> 'resolved' ORDER BY id;
