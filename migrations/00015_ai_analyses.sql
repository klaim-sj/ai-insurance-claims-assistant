-- +goose Up
-- Tahap 6: ringkasan dan penjelasan temuan oleh LLM. Bahan bantu petugas,
-- bukan keputusan klaim; temuan tetap berasal dari rule engine.

CREATE TABLE ai_analyses (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    claim_id       BIGINT      NOT NULL REFERENCES claims (id) ON DELETE RESTRICT,
    status         TEXT        NOT NULL CHECK (status IN ('running', 'completed', 'failed')),
    -- Model yang diminta dan model yang melayani (bisa model fallback).
    model          TEXT        NOT NULL,
    served_model   TEXT,
    prompt_version TEXT        NOT NULL,
    -- sha256(prompt_version, model, payload terpseudonim): input sama tidak
    -- dianalisis ulang.
    input_hash     TEXT        NOT NULL CHECK (input_hash ~ '^[0-9a-f]{64}$'),
    finding_count  INTEGER     NOT NULL CHECK (finding_count >= 0),
    summary        TEXT CHECK (summary IS NULL OR summary !~ '(^|[^0-9])[0-9]{16}($|[^0-9])'),
    -- Output model yang SUDAH lolos validasi backend (masih bertoken).
    output_json    JSONB CHECK (output_json IS NULL OR output_json::text !~ '(^|[^0-9])[0-9]{16}($|[^0-9])'),
    -- Peta token pseudonim -> nilai asli (tidak pernah dikirim ke model);
    -- isinya sama dengan nilai evidence temuan.
    token_map      JSONB CHECK (token_map IS NULL OR jsonb_typeof(token_map) = 'object'),
    error_code     TEXT CHECK (error_code IS NULL OR error_code ~ '^[A-Z_]{3,64}$'),
    attempts       INTEGER     NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    input_tokens   INTEGER     NOT NULL DEFAULT 0,
    output_tokens  INTEGER     NOT NULL DEFAULT 0,
    latency_ms     INTEGER     NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at   TIMESTAMPTZ,
    UNIQUE (claim_id, input_hash),
    -- Hasil hanya tersimpan bila valid; gagal selalu punya kode error.
    CHECK ((status = 'completed') = (output_json IS NOT NULL AND summary IS NOT NULL)),
    CHECK (status <> 'failed' OR error_code IS NOT NULL)
);

CREATE INDEX ai_analyses_claim_idx ON ai_analyses (claim_id, updated_at DESC);

CREATE TRIGGER ai_analyses_set_updated_at
    BEFORE UPDATE ON ai_analyses
    FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE IF EXISTS ai_analyses;
