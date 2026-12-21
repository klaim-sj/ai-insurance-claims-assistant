-- +goose Up
-- Tahap 5.6: alasan status field hasil ekstraksi dan MISSING_FIELD v3.

-- Alasan field tidak berstatus found (ditampilkan di UI). NULL untuk field
-- found dan untuk baris yang diekstrak sebelum Tahap 5.6.
ALTER TABLE extracted_fields
    ADD COLUMN status_reason TEXT CHECK (status_reason IS NULL OR status_reason IN (
        'label_not_found', 'label_found_value_empty', 'page_unreadable',
        'value_format_invalid', 'low_confidence', 'value_from_other_line'));

-- MISSING_FIELD v3: hanya bila label ditemukan tetapi nilainya kosong;
-- label tidak ditemukan menjadi NEEDS_MANUAL_VERIFICATION.
-- rule_config HARUS sama dengan internal/validation.DefaultRules.
UPDATE validation_rules SET is_active = false WHERE rule_code = 'MISSING_FIELD' AND version = 2;

INSERT INTO validation_rules (rule_code, name, description, document_type, rule_config, version) VALUES
('MISSING_FIELD', 'Field wajib kosong',
 'Label field wajib ditemukan pada dokumen berkualitas baik tetapi nilainya kosong. Label yang tidak ditemukan menjadi verifikasi manual (field tidak dapat ditemukan otomatis).', NULL,
 '{"required_fields": {"formulir_klaim": ["claimant_name", "policy_number", "event_date"], "identitas": ["claimant_name", "nik"], "kuitansi": ["claimant_name", "document_date", "amount"], "surat_keterangan_medis": ["claimant_name", "event_date"]}, "document_quality": {"min_mean_confidence": 60, "min_words": 5}, "require_label_found": true}', 3);

-- +goose Down
DELETE FROM validation_findings WHERE rule_id IN (
    SELECT id FROM validation_rules WHERE rule_code = 'MISSING_FIELD' AND version = 3);
DELETE FROM validation_rules WHERE rule_code = 'MISSING_FIELD' AND version = 3;
UPDATE validation_rules SET is_active = true WHERE rule_code = 'MISSING_FIELD' AND version = 2;
ALTER TABLE extracted_fields DROP COLUMN IF EXISTS status_reason;
