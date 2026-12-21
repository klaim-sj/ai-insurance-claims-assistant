// Package aianalysis menyusun ringkasan dan penjelasan temuan validasi
// dengan LLM (Tahap 6).
//
// Prinsip:
//   - LLM hanya merangkum dan menjelaskan temuan yang SUDAH dihasilkan rule
//     engine. Tidak membuat temuan baru, tidak mengubah status klaim, tidak
//     menyimpulkan layak/tidak layak, fraud, atau manfaat.
//   - Pelindungan data: nilai field (nama, nomor polis, tanggal, nominal,
//     NIK) tidak pernah dikirim; diganti token pseudonim per klaim
//     (NAMA_1, POLIS_1, ...). Teks OCR dan kutipan dokumen tidak dikirim,
//     sehingga isi dokumen tidak dapat menjadi instruksi bagi model.
//   - Seluruh output divalidasi di backend sebelum disimpan; output yang
//     tidak valid tidak pernah ditampilkan sebagai hasil.
package aianalysis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/pii"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// PromptVersion dicatat di ai_analyses.prompt_version; naikkan setiap kali
// prompt, schema, atau bentuk input berubah.
const PromptVersion = "ai-v1"

// FindingSource adalah satu temuan open dari rule engine (input builder).
type FindingSource struct {
	ID       int64
	Code     string
	Severity string
	Message  string
	Evidence []validation.Evidence
}

// ClaimSource adalah data klaim yang relevan.
type ClaimSource struct {
	ProductType  string
	ClaimantName string
	PolicyNumber string
}

// Input adalah payload yang dikirim ke model (sudah dipseudonimkan).
type Input struct {
	Claim    InputClaim     `json:"claim"`
	Findings []InputFinding `json:"findings"`
}

// InputClaim: data klaim; nilai pribadi berupa token.
type InputClaim struct {
	ProductType  string `json:"product_type"`
	ClaimantName string `json:"claimant_name"`
	PolicyNumber string `json:"policy_number"`
}

// InputFinding adalah satu temuan untuk model.
type InputFinding struct {
	FindingID   int64           `json:"finding_id"`
	Code        string          `json:"code"`
	Severity    string          `json:"severity"`
	RuleMessage string          `json:"rule_message"`
	Evidence    []InputEvidence `json:"evidence"`
}

// InputEvidence: rujukan bukti tanpa nilai asli dan tanpa kutipan.
type InputEvidence struct {
	Index        int    `json:"evidence_index"`
	Source       string `json:"source"`
	DocumentID   int64  `json:"document_id,omitempty"`
	DocumentType string `json:"document_type,omitempty"`
	Page         int    `json:"page,omitempty"`
	Field        string `json:"field,omitempty"`
	Value        string `json:"value,omitempty"` // token pseudonim, mis. NAMA_2
	Note         string `json:"note,omitempty"`  // sinyal sistem (confidence, alasan)
}

// TokenMap memetakan token pseudonim ke nilai asli (tidak pernah dikirim ke
// model; dipakai untuk menampilkan ringkasan di UI).
type TokenMap map[string]string

// Built adalah hasil BuildInput.
type Built struct {
	Input    Input
	JSON     []byte // payload yang dikirim (deterministik)
	Tokens   TokenMap
	Hash     string        // sha256(prompt version + model + payload)
	Findings map[int64]int // finding_id → jumlah evidence
}

// tokenizer memberi token yang sama untuk nilai yang sama (per kategori).
type tokenizer struct {
	byKey  map[string]string
	counts map[string]int
	tokens TokenMap
}

func newTokenizer() *tokenizer {
	return &tokenizer{byKey: map[string]string{}, counts: map[string]int{}, tokens: TokenMap{}}
}

// category memetakan field ke awalan token. Field tak dikenal tetap
// dipseudonimkan (NILAI_n) agar tidak ada nilai mentah yang lolos.
func category(field string) string {
	switch field {
	case "claimant_name":
		return "NAMA"
	case "policy_number":
		return "POLIS"
	case "nik":
		return "NIK"
	case "event_date", "document_date":
		return "TANGGAL"
	case "amount":
		return "NOMINAL"
	case "product_type", "document_type":
		return "" // bukan data pribadi; dikirim apa adanya
	}
	return "NILAI"
}

func normValue(v string) string {
	return strings.ToLower(strings.Join(strings.Fields(v), " "))
}

func (t *tokenizer) token(field, value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	cat := category(field)
	if cat == "" {
		return value
	}
	key := cat + "\x00" + normValue(value)
	if tok, ok := t.byKey[key]; ok {
		return tok
	}
	t.counts[cat]++
	tok := fmt.Sprintf("%s_%d", cat, t.counts[cat])
	t.byKey[key] = tok
	t.tokens[tok] = value
	return tok
}

// BuildInput menyusun payload yang dipseudonimkan. Urutan temuan dan
// evidence stabil (ID temuan naik), sehingga hash deterministik.
func BuildInput(model string, claim ClaimSource, findings []FindingSource) (Built, error) {
	t := newTokenizer()
	in := Input{Claim: InputClaim{
		ProductType:  claim.ProductType,
		ClaimantName: t.token("claimant_name", claim.ClaimantName),
		PolicyNumber: t.token("policy_number", claim.PolicyNumber),
	}}
	fs := append([]FindingSource(nil), findings...)
	sort.Slice(fs, func(i, j int) bool { return fs[i].ID < fs[j].ID })
	counts := map[int64]int{}
	for _, f := range fs {
		inf := InputFinding{FindingID: f.ID, Code: f.Code, Severity: f.Severity, RuleMessage: f.Message}
		for i, e := range f.Evidence {
			ie := InputEvidence{
				Index: i, Source: e.Source, DocumentID: e.DocumentID, DocumentType: e.DocumentType,
				Page: e.Page, Field: e.Field, Note: e.Note,
			}
			if e.Value != "" {
				ie.Value = t.token(e.Field, e.Value)
			}
			// Kutipan (Excerpt) sengaja tidak dikirim: teks dokumen bisa
			// memuat data pribadi atau instruksi.
			inf.Evidence = append(inf.Evidence, ie)
		}
		counts[f.ID] = len(inf.Evidence)
		in.Findings = append(in.Findings, inf)
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return Built{}, err
	}
	// Pertahanan berlapis: payload tidak boleh memuat pola NIK (utuh atau
	// tersamar) maupun nilai asli mana pun.
	if pii.ContainsUnmaskedNIK(string(raw)) || maskedNIKRe.Match(raw) {
		return Built{}, fmt.Errorf("%w: payload memuat pola NIK", ErrInputRejected)
	}
	if tok := leakedToken(in, t.tokens); tok != "" {
		return Built{}, fmt.Errorf("%w: nilai asli untuk %s muncul di teks payload", ErrInputRejected, tok)
	}
	sum := sha256.Sum256([]byte(PromptVersion + "\x00" + model + "\x00" + string(raw)))
	return Built{Input: in, JSON: raw, Tokens: t.tokens, Hash: hex.EncodeToString(sum[:]), Findings: counts}, nil
}

// ErrInputRejected: payload tidak lolos pemeriksaan kebocoran (pertahanan
// berlapis); analisis tidak dikirim ke model.
var ErrInputRejected = errors.New("payload AI ditolak pemeriksaan kebocoran")

// leakedToken memeriksa apakah nilai asli muncul di teks bebas payload
// (pesan aturan, catatan, jenis produk/dokumen). Nilai di field "value"
// sudah berupa token. Hanya nilai yang cukup khas yang diperiksa (≥ 4
// karakter dengan huruf, atau deret ≥ 6 digit) dan dicocokkan sebagai kata
// utuh, sehingga nominal "100" tidak dianggap bocor di "confidence 100.0".
func leakedToken(in Input, tokens TokenMap) string {
	texts := []string{in.Claim.ProductType}
	for _, f := range in.Findings {
		texts = append(texts, f.RuleMessage)
		for _, e := range f.Evidence {
			texts = append(texts, e.Note, e.DocumentType)
		}
	}
	keys := make([]string, 0, len(tokens))
	for k := range tokens {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, tok := range keys {
		v := strings.TrimSpace(tokens[tok])
		if !distinctive(v) {
			continue
		}
		re := regexp.MustCompile(`(?i)(^|[^\pL\pN])` + regexp.QuoteMeta(v) + `($|[^\pL\pN])`)
		for _, t := range texts {
			if re.MatchString(t) {
				return tok
			}
		}
	}
	return ""
}

func distinctive(v string) bool {
	letters, digits := 0, 0
	for _, r := range v {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsDigit(r):
			digits++
		}
	}
	return (letters > 0 && len([]rune(v)) >= 4) || digits >= 6
}
