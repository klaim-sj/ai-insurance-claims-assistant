-- +goose Up
-- Tahap 6.1: lease untuk baris ai_analyses yang sedang berjalan, agar dua
-- job untuk input yang sama tidak memanggil model bersamaan, dan baris yang
-- tertahan 'running' (worker mati) dapat dikenali lalu diambil alih.
ALTER TABLE ai_analyses
    ADD COLUMN lease_token      TEXT CHECK (lease_token IS NULL OR char_length(lease_token) BETWEEN 1 AND 100),
    ADD COLUMN lease_expires_at TIMESTAMPTZ;

-- Baris running lama (sebelum migration ini) dianggap terhenti.
UPDATE ai_analyses SET status = 'failed', error_code = 'AI_INTERRUPTED' WHERE status = 'running';

-- +goose Down
ALTER TABLE ai_analyses DROP COLUMN IF EXISTS lease_expires_at, DROP COLUMN IF EXISTS lease_token;
