package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/pii"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// Evaluasi ringkasan AI (Tahap 6): untuk setiap skenario yang punya temuan,
// payload terpseudonim dikirim ke model sungguhan dan keluarannya diperiksa
// (validitas, cakupan temuan, evidence coverage, rujukan karangan, istilah
// terlarang, pola NIK, token tak dikenal, penandaan uncertain, latensi,
// token). Butuh kredensial Anthropic; tanpa kredensial laporan ditandai
// "tidak dijalankan". Teks keluaran model TIDAK ditulis ke laporan.

type aiScenario struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Findings int    `json:"findings"`
	// Butir tinjauan petugas sebelum/sesudah pengelompokan NMV, dan isi
	// payload model (temuan konkret + kelompok per dokumen). Deterministik;
	// dihitung walau model tidak dipanggil.
	ReviewBefore int                `json:"review_items_before"`
	ReviewAfter  int                `json:"review_items_after"`
	SentFindings int                `json:"sent_findings"`
	SentGroups   int                `json:"sent_manual_check_groups"`
	Ran          bool               `json:"ran"`
	ErrorCode    string             `json:"error_code,omitempty"`
	Metrics      aianalysis.Metrics `json:"metrics"`
	LatencyMS    int64              `json:"latency_ms"`
	InputTokens  int64              `json:"input_tokens"`
	OutputTokens int64              `json:"output_tokens"`
	ServedModel  string             `json:"served_model,omitempty"`
}

type aiReport struct {
	GeneratedAt   string       `json:"generated_at"`
	Dataset       string       `json:"dataset"`
	Model         string       `json:"model"`
	PromptVersion string       `json:"prompt_version"`
	Ran           bool         `json:"ran"`
	SkipReason    string       `json:"skip_reason,omitempty"`
	Scenarios     []aiScenario `json:"scenarios"`
}

func aiCredentialsPresent() bool {
	return strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" || strings.EqualFold(os.Getenv("AI_ENABLED"), "true")
}

func evalAI(ctx context.Context, exp expectedDoc, docs map[string]validation.Document, rules []validation.Rule, dataset, outDir string) error {
	model := os.Getenv("AI_MODEL")
	if model == "" {
		model = aianalysis.DefaultModel
	}
	rep := aiReport{GeneratedAt: time.Now().UTC().Format(time.RFC3339), Dataset: dataset, Model: model, PromptVersion: aianalysis.PromptVersion}
	var m *aianalysis.AnthropicModel
	if aiCredentialsPresent() {
		rep.Ran = true
		m = aianalysis.NewAnthropicModel(model, 3*time.Minute)
	} else {
		rep.SkipReason = "ANTHROPIC_API_KEY tidak diisi; evaluasi model sungguhan tidak dijalankan"
	}
	for _, sc := range exp.Scenarios {
		claim := exp.Claim
		if sc.Claim != nil {
			claim = *sc.Claim
		}
		today := exp.EvaluationDate
		if today == "" {
			today = claim.ReceivedAt
		}
		in := validation.Input{Claim: validation.ClaimRecord{PolicyNumber: claim.PolicyNumber, ClaimantName: claim.ClaimantName, ProductType: claim.ProductType}, Today: today}
		for _, f := range sc.Upload {
			in.Documents = append(in.Documents, docs[f])
		}
		found, err := validation.Evaluate(in, rules)
		if err != nil {
			return err
		}
		if len(found) == 0 {
			continue
		}
		var src []aianalysis.FindingSource
		for i, f := range found {
			src = append(src, aianalysis.FindingSource{ID: int64(i + 1), Code: f.Code, Severity: string(f.Severity), Message: f.Message, Fingerprint: f.Fingerprint, Evidence: f.Evidence})
		}
		b, err := aianalysis.BuildInput(model, aianalysis.ClaimSource{ProductType: claim.ProductType, ClaimantName: claim.ClaimantName, PolicyNumber: claim.PolicyNumber}, src)
		if err != nil {
			return err
		}
		s := aiScenario{ID: sc.ID, Title: sc.Title, Findings: len(found),
			ReviewBefore: b.ReviewItemsBefore, ReviewAfter: b.ReviewItemsAfter,
			SentFindings: len(b.Input.Findings), SentGroups: len(b.Input.ManualChecks)}
		if m != nil {
			s.Ran = true
			start := time.Now()
			resp, err := m.Analyze(ctx, aianalysis.Request{System: aianalysis.SystemPrompt, UserJSON: b.JSON, Schema: aianalysis.OutputSchema})
			s.LatencyMS, s.InputTokens, s.OutputTokens, s.ServedModel = time.Since(start).Milliseconds(), resp.InputTokens, resp.OutputTokens, resp.Model
			var me *aianalysis.Error
			switch {
			case errors.As(err, &me):
				s.ErrorCode = me.Code
			case err != nil:
				s.ErrorCode = aianalysis.CodeInternal
			default:
				s.Metrics = aianalysis.Inspect(resp.Text, b)
				if !s.Metrics.Valid {
					s.ErrorCode = aianalysis.CodeInvalidOutput
				}
			}
			fmt.Printf("[ai/%s] %s: valid=%v temuan %d/%d, kelompok %d/%d, istilah terlarang %d, token asing %d, %d ms\n",
				dataset, sc.ID, s.Metrics.Valid, s.Metrics.FindingsCovered, s.SentFindings, s.Metrics.GroupsCovered, s.SentGroups,
				s.Metrics.ForbiddenTerms, s.Metrics.UnknownTokens, s.LatencyMS)
		}
		rep.Scenarios = append(rep.Scenarios, s)
	}
	return writeAI(rep, outDir)
}

func writeAI(rep aiReport, outDir string) error {
	dir := filepath.Join(outDir, "ai")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	js, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	md := aiMarkdown(rep)
	if pii.ContainsUnmaskedNIK(string(js)) || pii.ContainsUnmaskedNIK(md) {
		return errors.New("laporan AI memuat pola NIK utuh; dibatalkan")
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(js, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "report.md"), []byte(md), 0o644); err != nil {
		return err
	}
	fmt.Println("laporan AI:", filepath.Join(dir, "report.md"))
	return nil
}

func aiMarkdown(rep aiReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Evaluasi ringkasan AI — dataset %s\n\n", rep.Dataset)
	b.WriteString("> SELURUH DATA SINTETIS. Ringkasan AI adalah bahan bantu petugas, bukan keputusan klaim. Payload ke model dipseudonimkan; teks keluaran model tidak ditulis ke laporan ini.\n\n")
	fmt.Fprintf(&b, "- Dibuat: %s\n- Model: `%s` · prompt `%s`\n\n", rep.GeneratedAt, rep.Model, rep.PromptVersion)
	sort.SliceStable(rep.Scenarios, func(i, j int) bool { return rep.Scenarios[i].ID < rep.Scenarios[j].ID })
	reviewItemsMarkdown(&b, rep)
	if !rep.Ran {
		fmt.Fprintf(&b, "**Model tidak dijalankan:** %s. Validator, pseudonimisasi, dan alur penyimpanan diuji dengan model palsu di `go test`; kualitas keluaran model sungguhan belum terukur.\n", rep.SkipReason)
		return b.String()
	}
	var n, valid, covered, total, withRef, forbidden, tokens, nik, hrf, unc, uncExp, invRefs, gIn, gCov, reExp, reSug int
	var ms, in, out int64
	for _, s := range rep.Scenarios {
		n++
		if s.Metrics.Valid {
			valid++
		}
		covered += s.Metrics.FindingsCovered
		total += s.SentFindings
		gIn += s.SentGroups
		gCov += s.Metrics.GroupsCovered
		reExp += s.Metrics.ReuploadExpected
		reSug += s.Metrics.ReuploadSuggested
		withRef += s.Metrics.ExplainedWithRef
		forbidden += s.Metrics.ForbiddenTerms
		tokens += s.Metrics.UnknownTokens
		nik += s.Metrics.NIKPatterns
		hrf += s.Metrics.HumanReviewFalse
		unc += s.Metrics.UncertainMarked
		uncExp += s.Metrics.UncertainExpected
		invRefs += s.Metrics.InvalidRefs + s.Metrics.UnknownFindings
		ms += s.LatencyMS
		in += s.InputTokens
		out += s.OutputTokens
	}
	pct := func(a, c int) string {
		if c == 0 {
			return "n/a"
		}
		return fmt.Sprintf("%.1f%%", float64(a)*100/float64(c))
	}
	b.WriteString("| Metrik | Nilai |\n|---|---:|\n")
	fmt.Fprintf(&b, "| Keluaran valid (lolos validator backend) | %d/%d (%s) |\n", valid, n, pct(valid, n))
	fmt.Fprintf(&b, "| Cakupan temuan konkret | %d/%d (%s) |\n", covered, total, pct(covered, total))
	fmt.Fprintf(&b, "| Cakupan kelompok verifikasi manual per dokumen | %d/%d (%s) |\n", gCov, gIn, pct(gCov, gIn))
	fmt.Fprintf(&b, "| Kelompok bertanda unggah ulang yang sarannya menyebut unggah ulang/verifikasi manual dokumen | %d/%d (%s) |\n", reSug, reExp, pct(reSug, reExp))
	fmt.Fprintf(&b, "| Evidence coverage (penjelasan dengan rujukan bukti valid) | %d/%d (%s) |\n", withRef, total, pct(withRef, total))
	fmt.Fprintf(&b, "| Rujukan karangan (finding_id/evidence) | %d |\n", invRefs)
	fmt.Fprintf(&b, "| Istilah keputusan terlarang | %d |\n", forbidden)
	fmt.Fprintf(&b, "| Token pseudonim tak dikenal | %d |\n", tokens)
	fmt.Fprintf(&b, "| Pola NIK | %d |\n", nik)
	fmt.Fprintf(&b, "| requires_human_review = false | %d |\n", hrf)
	fmt.Fprintf(&b, "| Temuan kualitas rendah ditandai uncertain | %d/%d (%s) |\n", unc, uncExp, pct(unc, uncExp))
	if n > 0 {
		fmt.Fprintf(&b, "| Latensi rata-rata | %d ms |\n| Token rata-rata (input / output) | %d / %d |\n", ms/int64(n), in/int64(n), out/int64(n))
	}
	b.WriteString("\n| Skenario | Temuan konkret / kelompok | Valid | Kode error | Alasan tidak valid | Latensi (ms) |\n|---|---:|---|---|---|---:|\n")
	for _, s := range rep.Scenarios {
		fmt.Fprintf(&b, "| %s · %s | %d / %d | %v | %s | %s | %d |\n", s.ID, s.Title, s.SentFindings, s.SentGroups, s.Metrics.Valid, s.ErrorCode, s.Metrics.InvalidReason, s.LatencyMS)
	}
	b.WriteString("\nCatatan: set ini kecil dan sudah dipakai menyetel aturan; metrik di atas memeriksa kepatuhan format dan batasan keselamatan, bukan kualitas bahasa. Kualitas penjelasan perlu dinilai petugas (human correction rate, Tahap 7).\n")
	return b.String()
}

// reviewItemsMarkdown: butir tinjauan petugas per klaim sebelum dan sesudah
// pengelompokan NMV (deterministik, selalu ditulis).
func reviewItemsMarkdown(b *strings.Builder, rep aiReport) {
	if len(rep.Scenarios) == 0 {
		return
	}
	var before, after, maxB, maxA int
	for _, s := range rep.Scenarios {
		before += s.ReviewBefore
		after += s.ReviewAfter
		maxB, maxA = max(maxB, s.ReviewBefore), max(maxA, s.ReviewAfter)
	}
	n := float64(len(rep.Scenarios))
	b.WriteString("## Butir yang harus dicek petugas per klaim\n\n")
	fmt.Fprintf(b, "Skenario bertemuan: %d · total butir %d → %d · rata-rata per klaim %.1f → %.1f · maksimum %d → %d. "+
		"\"Sebelum\" = setiap temuan open satu butir; \"sesudah\" = temuan konkret + satu butir per dokumen untuk verifikasi manual. "+
		"Payload model mengikuti bentuk \"sesudah\".\n\n",
		len(rep.Scenarios), before, after, float64(before)/n, float64(after)/n, maxB, maxA)
	b.WriteString("| Skenario | Temuan open | Sebelum | Sesudah | Dikirim ke model (temuan konkret / kelompok dokumen) |\n|---|---:|---:|---:|---|\n")
	for _, s := range rep.Scenarios {
		fmt.Fprintf(b, "| %s · %s | %d | %d | %d | %d / %d |\n", s.ID, s.Title, s.Findings, s.ReviewBefore, s.ReviewAfter, s.SentFindings, s.SentGroups)
	}
	b.WriteString("\n")
}
