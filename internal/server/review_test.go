package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// Tahap 6.2: NEEDS_MANUAL_VERIFICATION dikelompokkan per dokumen di UI dan
// di input AI; temuan konkret tetap tampil sendiri.
func TestFindingsNMVGroupedPerDocument(t *testing.T) {
	e := newEnv(t, nil)
	c, cl, _ := e.officerClaim()
	ctx := context.Background()
	ai := aianalysis.NewService(e.pool, stubModel{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ai.SetQueue(&recordQueue{})
	e.srv.ai = ai
	off := claims.Actor{UserID: e.users[authz.RoleClaimsOfficer].ID, Role: authz.RoleClaimsOfficer}
	if _, err := e.srv.claims.TransitionStatus(ctx, off, cl.ID, claims.StatusSubmitted, ""); err != nil {
		t.Fatal(err)
	}
	// Data sintetis: formulir buram, tiga field terbaca tidak pasti.
	docID, _ := e.seedProcessed(cl.ID, map[string][3]string{
		"claimant_name": {"Nama Fiktif Uji", "uncertain", "40"},
		"policy_number": {"POL-DEMO-0001", "uncertain", "40"},
		"event_date":    {"2026-10-10", "uncertain", "40"},
	})
	if _, err := e.srv.val.Run(ctx, cl.ID, validation.TriggerManual); err != nil {
		t.Fatal(err)
	}
	p, err := e.srv.val.Findings(ctx, off, cl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.NMVGroups) != 1 || p.NMVGroups[0].DocumentID != docID || p.NMVGroups[0].Count() < 2 || !p.NMVGroups[0].SuggestReupload {
		t.Fatalf("kelompok NMV: %+v", p.NMVGroups)
	}
	for _, f := range p.Open {
		if f.Code == validation.CodeNeedsManualVerification {
			t.Fatalf("NMV tidak boleh tampil sebagai temuan lepas: %+v", f)
		}
	}
	if p.ReviewItemsBefore <= p.ReviewItemsAfter || p.ReviewItemsAfter != len(p.Open)+1 {
		t.Fatalf("butir tinjauan %d→%d (open %d)", p.ReviewItemsBefore, p.ReviewItemsAfter, len(p.Open))
	}
	if _, err := ai.Run(ctx, cl.ID, aianalysis.TriggerManual, 1, aianalysis.MaxAttempts, "job:test"); err != nil {
		t.Fatal(err)
	}

	resp, body := e.get(c, fmt.Sprintf("/claims/%d", cl.ID))
	if resp.StatusCode != 200 {
		t.Fatalf("detail = %d", resp.StatusCode)
	}
	panel := section(body, "findings")
	head := fmt.Sprintf("(dok. #%d): %d butir perlu dicek manual", docID, p.NMVGroups[0].Count())
	for _, want := range []string{
		head, "<details", "unggah ulang dokumen yang lebih jelas",
		fmt.Sprintf("%d temuan terbuka diringkas menjadi <strong>%d butir tinjauan", p.ReviewItemsBefore, p.ReviewItemsAfter),
		fmt.Sprintf("/claims/%d?to=need_documents#transition-heading", cl.ID),
		"Kelompok uji: beberapa butir dokumen ini perlu dicek manual.",         // catatan AI per dokumen
		fmt.Sprintf("/claims/%d/documents/%d/hasil?hal=1#hal-1", cl.ID, docID), // bukti tetap bisa dibuka
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel temuan tidak memuat %q", want)
		}
	}
	// Butir NMV hanya ada di dalam <details>, tidak di daftar utama.
	i := strings.Index(panel, "<details")
	if i < 0 || strings.Contains(panel[:i], "Perlu verifikasi manual") {
		t.Error("butir NMV tampil di luar kelompok")
	}
	low := strings.ToLower(panel)
	for _, bad := range []string{"ditolak", "tidak layak", "fraud"} {
		if strings.Contains(low, bad) {
			t.Errorf("panel memakai istilah %q", bad)
		}
	}
}
