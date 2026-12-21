-- Tahap 6: analisis AI.

-- name: StartAIAnalysis :one
-- Membuat atau mengambil alih baris (claim_id, input_hash). Analisis yang
-- sudah completed tidak diulang: tidak ada baris yang dikembalikan.
INSERT INTO ai_analyses (claim_id, status, model, prompt_version, input_hash, finding_count, attempts)
VALUES ($1, 'running', $2, $3, $4, $5, 1)
ON CONFLICT (claim_id, input_hash) DO UPDATE
SET status = 'running', error_code = NULL, attempts = ai_analyses.attempts + 1
WHERE ai_analyses.status <> 'completed'
RETURNING *;

-- name: CompleteAIAnalysis :exec
UPDATE ai_analyses
SET status = 'completed', summary = $2, output_json = $3, token_map = $4, served_model = $5,
    input_tokens = $6, output_tokens = $7, latency_ms = $8, error_code = NULL, completed_at = now()
WHERE id = $1;

-- name: FailAIAnalysis :exec
UPDATE ai_analyses
SET status = 'failed', error_code = $2, served_model = $3, input_tokens = $4, output_tokens = $5, latency_ms = $6
WHERE id = $1 AND status <> 'completed';

-- name: LatestAIAnalysis :one
SELECT * FROM ai_analyses WHERE claim_id = $1 ORDER BY updated_at DESC, id DESC LIMIT 1;

-- name: GetAIAnalysisByHash :one
SELECT * FROM ai_analyses WHERE claim_id = $1 AND input_hash = $2;

-- name: ListOpenFindingsForAI :many
SELECT * FROM validation_findings WHERE claim_id = $1 AND status = 'open' ORDER BY id;
