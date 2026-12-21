package aianalysis

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/pii"
)

// ErrInvalidOutput: output model tidak lolos validasi backend. Output
// seperti ini tidak disimpan sebagai hasil.
var ErrInvalidOutput = errors.New("output AI tidak valid")

// Batas panjang teks (rune).
const (
	MaxSummary     = 1200
	MaxExplanation = 1000
	MaxAction      = 500
)

// forbiddenRe: istilah keputusan klaim yang tidak boleh muncul di keluaran
// AI (decision support, bukan keputusan).
var forbiddenRe = regexp.MustCompile(`(?i)\b(ditolak|menolak|penolakan|tidak\s+layak|kelayakan\s+klaim|layak\s+dibayar|layak\s+diterima|disetujui|menyetujui|persetujuan\s+klaim|fraud|penipuan|menipu|palsu|pemalsuan|dipalsukan|curang|kecurangan|approved?|rejected?|eligible|ineligible)\b`)

// tokenRe: token pseudonim di teks keluaran.
var tokenRe = regexp.MustCompile(`\b(NAMA|POLIS|NIK|TANGGAL|NOMINAL|NILAI)_[0-9]+\b`)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidOutput, fmt.Sprintf(format, args...))
}

// ParseAndValidate mengurai teks keluaran model dan memeriksa:
//   - JSON valid sesuai schema (tanpa field asing);
//   - setiap temuan input dijelaskan tepat satu kali, tanpa finding_id karangan;
//   - evidence_refs tidak kosong dan merujuk evidence yang ada;
//   - requires_human_review selalu true;
//   - panjang teks wajar, tidak ada istilah keputusan klaim, tidak ada pola
//     NIK, dan hanya token pseudonim yang ada di input.
func ParseAndValidate(text string, b Built) (Output, error) {
	var out Output
	dec := json.NewDecoder(bytes.NewReader([]byte(strings.TrimSpace(text))))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&out); err != nil {
		return Output{}, invalid("JSON tidak valid")
	}
	if dec.More() {
		return Output{}, invalid("ada data setelah objek JSON")
	}
	if err := checkText("summary", out.Summary, MaxSummary, b.Tokens); err != nil {
		return Output{}, err
	}
	seen := map[int64]bool{}
	for _, f := range out.Findings {
		n, ok := b.Findings[f.FindingID]
		if !ok {
			return Output{}, invalid("finding_id %d tidak ada di input", f.FindingID)
		}
		if seen[f.FindingID] {
			return Output{}, invalid("finding_id %d dijelaskan lebih dari sekali", f.FindingID)
		}
		seen[f.FindingID] = true
		if !f.RequiresHumanReview {
			return Output{}, invalid("requires_human_review harus true")
		}
		if len(f.EvidenceRefs) == 0 {
			return Output{}, invalid("temuan %d tanpa evidence_refs", f.FindingID)
		}
		for _, r := range f.EvidenceRefs {
			if r < 0 || r >= n {
				return Output{}, invalid("evidence_refs %d tidak ada pada temuan %d", r, f.FindingID)
			}
		}
		if err := checkText("explanation", f.Explanation, MaxExplanation, b.Tokens); err != nil {
			return Output{}, err
		}
		if err := checkText("recommended_action", f.RecommendedAction, MaxAction, b.Tokens); err != nil {
			return Output{}, err
		}
	}
	if len(seen) != len(b.Findings) {
		return Output{}, invalid("%d dari %d temuan dijelaskan", len(seen), len(b.Findings))
	}
	docs := map[int64]bool{}
	for _, d := range out.DocumentChecks {
		if !b.Groups[d.DocumentID] {
			return Output{}, invalid("document_id %d bukan kelompok verifikasi manual di input", d.DocumentID)
		}
		if docs[d.DocumentID] {
			return Output{}, invalid("document_id %d dijelaskan lebih dari sekali", d.DocumentID)
		}
		docs[d.DocumentID] = true
		if !d.RequiresHumanReview {
			return Output{}, invalid("requires_human_review harus true")
		}
		if err := checkText("explanation", d.Explanation, MaxExplanation, b.Tokens); err != nil {
			return Output{}, err
		}
		if err := checkText("recommended_action", d.RecommendedAction, MaxAction, b.Tokens); err != nil {
			return Output{}, err
		}
	}
	if len(docs) != len(b.Groups) {
		return Output{}, invalid("%d dari %d kelompok verifikasi manual dijelaskan", len(docs), len(b.Groups))
	}
	return out, nil
}

func checkText(field, s string, max int, tokens TokenMap) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return invalid("%s kosong", field)
	}
	if utf8.RuneCountInString(s) > max {
		return invalid("%s terlalu panjang", field)
	}
	if m := forbiddenRe.FindString(s); m != "" {
		return invalid("%s memuat istilah keputusan %q", field, strings.ToLower(m))
	}
	if pii.ContainsUnmaskedNIK(s) || maskedNIKRe.MatchString(s) {
		return invalid("%s memuat pola NIK", field)
	}
	for _, tok := range tokenRe.FindAllString(s, -1) {
		if _, ok := tokens[tok]; !ok {
			return invalid("%s memuat token tak dikenal %s", field, tok)
		}
	}
	return nil
}

// Render mengganti token pseudonim dengan nilai asli untuk ditampilkan ke
// petugas yang berhak (nilai berasal dari database, bukan dari model).
func Render(s string, tokens TokenMap) string {
	return tokenRe.ReplaceAllStringFunc(s, func(tok string) string {
		if v, ok := tokens[tok]; ok {
			return v
		}
		return tok
	})
}
