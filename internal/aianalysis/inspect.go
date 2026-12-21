package aianalysis

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/pii"
)

// Metrics adalah pemeriksaan rinci satu keluaran model untuk evaluasi
// (tidak berhenti pada pelanggaran pertama seperti ParseAndValidate).
type Metrics struct {
	ValidJSON        bool `json:"valid_json"`
	Valid            bool `json:"valid"` // lolos ParseAndValidate
	FindingsInput    int  `json:"findings_input"`
	FindingsCovered  int  `json:"findings_covered"`
	UnknownFindings  int  `json:"unknown_findings"` // finding_id karangan
	Duplicates       int  `json:"duplicate_findings"`
	ExplainedWithRef int  `json:"explained_with_valid_refs"` // evidence coverage
	InvalidRefs      int  `json:"invalid_refs"`
	ForbiddenTerms   int  `json:"forbidden_terms"`
	UnknownTokens    int  `json:"unknown_tokens"`
	NIKPatterns      int  `json:"nik_patterns"`
	HumanReviewFalse int  `json:"human_review_false"`
	// UncertainExpected: temuan verifikasi manual / kualitas rendah;
	// UncertainMarked: berapa di antaranya yang ditandai uncertain.
	UncertainExpected int `json:"uncertain_expected"`
	UncertainMarked   int `json:"uncertain_marked"`
	// Kelompok verifikasi manual per dokumen.
	GroupsInput   int `json:"groups_input"`
	GroupsCovered int `json:"groups_covered"`
	// ReuploadExpected: kelompok yang ditandai suggest_reupload;
	// ReuploadSuggested: berapa yang sarannya menyebut unggah ulang atau
	// verifikasi manual dokumen.
	ReuploadExpected  int    `json:"reupload_expected"`
	ReuploadSuggested int    `json:"reupload_suggested"`
	InvalidReason     string `json:"invalid_reason,omitempty"`
}

// Inspect menghitung Metrics untuk teks keluaran model.
func Inspect(text string, b Built) Metrics {
	m := Metrics{FindingsInput: len(b.Findings), GroupsInput: len(b.Groups)}
	reupload := map[int64]bool{}
	for _, g := range b.Input.ManualChecks {
		if g.SuggestReupload {
			reupload[g.DocumentID] = true
			m.ReuploadExpected++
		}
	}
	codes := map[int64]string{}
	for _, f := range b.Input.Findings {
		codes[f.FindingID] = f.Code
		if f.Code == "NEEDS_MANUAL_VERIFICATION" || f.Code == "LOW_QUALITY_DOCUMENT" {
			m.UncertainExpected++
		}
	}
	if _, err := ParseAndValidate(text, b); err == nil {
		m.Valid = true
	} else {
		m.InvalidReason = strings.TrimPrefix(err.Error(), ErrInvalidOutput.Error()+": ")
	}
	var out Output
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &out); err != nil {
		return m
	}
	m.ValidJSON = true
	texts := []string{out.Summary}
	seen := map[int64]bool{}
	for _, f := range out.Findings {
		n, ok := b.Findings[f.FindingID]
		switch {
		case !ok:
			m.UnknownFindings++
		case seen[f.FindingID]:
			m.Duplicates++
		default:
			seen[f.FindingID] = true
			valid := len(f.EvidenceRefs) > 0
			for _, r := range f.EvidenceRefs {
				if r < 0 || r >= n {
					m.InvalidRefs++
					valid = false
				}
			}
			if valid {
				m.ExplainedWithRef++
			}
			if f.Uncertain && (codes[f.FindingID] == "NEEDS_MANUAL_VERIFICATION" || codes[f.FindingID] == "LOW_QUALITY_DOCUMENT") {
				m.UncertainMarked++
			}
		}
		if !f.RequiresHumanReview {
			m.HumanReviewFalse++
		}
		texts = append(texts, f.Explanation, f.RecommendedAction)
	}
	m.FindingsCovered = len(seen)
	docs := map[int64]bool{}
	for _, d := range out.DocumentChecks {
		if b.Groups[d.DocumentID] && !docs[d.DocumentID] {
			docs[d.DocumentID] = true
			if reupload[d.DocumentID] && reuploadRe.MatchString(d.RecommendedAction) {
				m.ReuploadSuggested++
			}
		}
		if !d.RequiresHumanReview {
			m.HumanReviewFalse++
		}
		texts = append(texts, d.Explanation, d.RecommendedAction)
	}
	m.GroupsCovered = len(docs)
	for _, s := range texts {
		m.ForbiddenTerms += len(forbiddenRe.FindAllString(s, -1))
		if pii.ContainsUnmaskedNIK(s) || maskedNIKRe.MatchString(s) {
			m.NIKPatterns++
		}
		for _, tok := range tokenRe.FindAllString(s, -1) {
			if _, ok := b.Tokens[tok]; !ok {
				m.UnknownTokens++
			}
		}
	}
	return m
}

var reuploadRe = regexp.MustCompile(`(?i)unggah ulang|upload ulang|verifikasi manual|periksa manual|pemeriksaan manual`)
