package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// stubModel menjelaskan setiap temuan dengan token dari input.
type stubModel struct{}

func (stubModel) Name() string { return aianalysis.DefaultModel }
func (stubModel) Analyze(_ context.Context, req aianalysis.Request) (aianalysis.Response, error) {
	var in aianalysis.Input
	if err := json.Unmarshal(req.UserJSON, &in); err != nil {
		return aianalysis.Response{}, err
	}
	out := aianalysis.Output{Summary: "Data peserta " + in.Claim.ClaimantName + " perlu ditinjau."}
	for _, f := range in.Findings {
		out.Findings = append(out.Findings, aianalysis.OutputFinding{
			FindingID: f.FindingID, Explanation: "Penjelasan uji untuk " + f.Code + ".",
			RecommendedAction: "Cocokkan dengan pratinjau dokumen.", EvidenceRefs: []int{0}, RequiresHumanReview: true,
		})
	}
	for _, g := range in.ManualChecks {
		out.DocumentChecks = append(out.DocumentChecks, aianalysis.OutputDocumentCheck{
			DocumentID: g.DocumentID, Explanation: "Kelompok uji: beberapa butir dokumen ini perlu dicek manual.",
			RecommendedAction: "Minta unggah ulang dokumen yang lebih jelas atau verifikasi manual dokumen ini.", RequiresHumanReview: true,
		})
	}
	raw, _ := json.Marshal(out)
	return aianalysis.Response{Text: string(raw), Model: aianalysis.DefaultModel}, nil
}

func TestAIPanel(t *testing.T) {
	e := newEnv(t, nil)
	c, cl, token := e.officerClaim()
	ctx := context.Background()

	// Default: AI nonaktif.
	_, body := e.get(c, fmt.Sprintf("/claims/%d", cl.ID))
	if !strings.Contains(section(body, "ai-summary"), "Ringkasan AI tidak aktif") {
		t.Fatal("panel harus menyatakan AI tidak aktif")
	}

	ai := aianalysis.NewService(e.pool, stubModel{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	q := &recordQueue{}
	ai.SetQueue(q)
	e.srv.ai = ai

	off := claims.Actor{UserID: e.users[authz.RoleClaimsOfficer].ID, Role: authz.RoleClaimsOfficer}
	if _, err := e.srv.claims.TransitionStatus(ctx, off, cl.ID, claims.StatusSubmitted, ""); err != nil {
		t.Fatal(err)
	}
	e.seedProcessed(cl.ID, map[string][3]string{
		"claimant_name": {"Nama Fiktif Lain", "found", "97"},
		"policy_number": {"POL-DEMO-0001", "found", "97"},
		"event_date":    {"2026-10-10", "found", "97"},
	})
	if _, err := e.srv.val.Run(ctx, cl.ID, validation.TriggerManual); err != nil {
		t.Fatal(err)
	}
	// Petugas meminta ringkasan.
	resp, _ := e.post(c, fmt.Sprintf("/claims/%d/ai", cl.ID), url.Values{"csrf_token": {token}})
	if resp.StatusCode != http.StatusSeeOther || len(q.calls) != 1 {
		t.Fatalf("permintaan ringkasan = %d, antrean %d", resp.StatusCode, len(q.calls))
	}
	if _, err := ai.Run(ctx, cl.ID, aianalysis.TriggerManual, 1, aianalysis.MaxAttempts, "job:test"); err != nil {
		t.Fatal(err)
	}
	_, body = e.get(c, fmt.Sprintf("/claims/%d", cl.ID))
	panel := section(body, "ai-summary")
	for _, want := range []string{"Ringkasan AI", "bukan keputusan klaim", "Data peserta Nama Fiktif Uji perlu ditinjau.", "Buat ulang ringkasan"} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel AI tidak memuat %q", want)
		}
	}
	findings := section(body, "findings")
	if !strings.Contains(findings, "Penjelasan AI") || !strings.Contains(findings, "Penjelasan uji untuk NAME_MISMATCH.") {
		t.Error("penjelasan AI per temuan tidak tampil")
	}
	if strings.Contains(panel+findings, "NAMA_") {
		t.Error("token pseudonim tidak boleh tampil ke petugas")
	}
	for _, bad := range []string{"ditolak", "tidak layak", "disetujui"} {
		if strings.Contains(strings.ToLower(panel), bad) {
			t.Errorf("panel AI memakai istilah %q", bad)
		}
	}
	// Status klaim tidak diubah oleh AI (tetap needs_review dari validasi).
	if got, _ := e.q.GetClaim(ctx, cl.ID); got.Status != string(claims.StatusNeedsReview) {
		t.Fatalf("status %s", got.Status)
	}
}

func TestAIRunCrossOfficerDenied(t *testing.T) {
	e := newEnv(t, nil)
	other := e.secondOfficer()
	foreign := e.seedClaim(other.ID, "POL-DEMO-0002")
	ai := aianalysis.NewService(e.pool, stubModel{}, nil)
	q := &recordQueue{}
	ai.SetQueue(q)
	e.srv.ai = ai
	c := e.loggedIn(authz.RoleClaimsOfficer)
	token := e.csrfToken(c, "/claims")
	if resp, _ := e.post(c, fmt.Sprintf("/claims/%d/ai", foreign.ID), url.Values{"csrf_token": {token}}); resp.StatusCode != http.StatusForbidden || len(q.calls) != 0 {
		t.Fatalf("petugas lain meminta ringkasan AI: %d", resp.StatusCode)
	}
	a := e.loggedIn(authz.RoleAdmin)
	at := e.csrfToken(a, "/dashboard")
	if resp, _ := e.post(a, fmt.Sprintf("/claims/%d/ai", foreign.ID), url.Values{"csrf_token": {at}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin meminta ringkasan AI: %d", resp.StatusCode)
	}
}

type recordQueue struct{ calls []int64 }

func (r *recordQueue) EnqueueAIAnalysis(_ context.Context, id int64, _ string) error {
	r.calls = append(r.calls, id)
	return nil
}
