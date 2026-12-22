package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/db"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

func (e *testEnv) findingID(claimID int64, code string) int64 {
	e.t.Helper()
	fs, err := e.q.ListClaimFindings(context.Background(), claimID)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, f := range fs {
		if f.FindingCode == code {
			return f.ID
		}
	}
	e.t.Fatalf("temuan %s tidak ada", code)
	return 0
}

var (
	versionRe  = regexp.MustCompile(`name="version" value="([0-9a-f]{16})"`)
	bulkItemRe = regexp.MustCompile(`name="item" value="([0-9]+:[0-9a-f]{16})"`)
	analysisRe = regexp.MustCompile(`name="ai_analysis_id" value="([0-9]+)"`)
)

// card mengembalikan HTML satu kartu temuan.
func card(t *testing.T, body string, id int64) string {
	t.Helper()
	i := strings.Index(body, fmt.Sprintf(`id="finding-%d"`, id))
	if i < 0 {
		t.Fatalf("kartu temuan %d tidak ada", id)
	}
	rest := body[i:]
	if j := strings.Index(rest[1:], `id="finding-`); j >= 0 {
		return rest[:j+1]
	}
	return rest
}

// Alur penuh lewat HTTP dengan form yang benar-benar dirender.
func TestReviewFlowHTTP(t *testing.T) {
	e := newEnv(t, nil)
	c, cl, token := e.officerClaim()
	ctx := context.Background()
	ai := aianalysis.NewService(e.pool, stubModel{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ai.SetQueue(&recordQueue{})
	e.srv.ai = ai
	off := claims.Actor{UserID: e.users[authz.RoleClaimsOfficer].ID, Role: authz.RoleClaimsOfficer}
	if _, err := e.srv.claims.TransitionStatus(ctx, off, cl.ID, claims.StatusSubmitted, ""); err != nil {
		t.Fatal(err)
	}
	docID, _ := e.seedProcessed(cl.ID, map[string][3]string{
		"claimant_name": {"Nama Fiktif Uji", "uncertain", "40"},
		"policy_number": {"POL-DEMO-0009", "found", "97"},
		"event_date":    {"2026-10-10", "uncertain", "40"},
	})
	if _, err := e.srv.val.Run(ctx, cl.ID, validation.TriggerManual); err != nil {
		t.Fatal(err)
	}
	if _, err := ai.Run(ctx, cl.ID, aianalysis.TriggerManual, 1, 1, "job:uji"); err != nil {
		t.Fatal(err)
	}
	detail := fmt.Sprintf("/claims/%d", cl.ID)
	_, body := e.get(c, detail)
	for _, want := range []string{"Tandai sudah ditinjau", "bukan keputusan manfaat klaim", `aria-describedby="review-complete-help" disabled`,
		"Jangan menulis data pribadi atau informasi medis", "Mengikuti saran", "Semua field dokumen ini sudah saya cek"} {
		if !strings.Contains(body, want) {
			t.Errorf("detail tidak memuat %q", want)
		}
	}
	if strings.Contains(body, `name="to" value="reviewed"`) {
		t.Error("reviewed hanya lewat tombol khusus")
	}
	// Tombol nonaktif bukan satu-satunya penjaga.
	if resp, _ := e.post(c, detail+"/review/complete", url.Values{"csrf_token": {token}}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("complete dengan temuan open = %d", resp.StatusCode)
	}
	if resp, _ := e.post(c, detail+"/status", url.Values{"csrf_token": {token}, "to": {"reviewed"}}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("form status dengan temuan open = %d", resp.StatusCode)
	}

	analysis := analysisRe.FindStringSubmatch(body)[1]
	decide := func(client *http.Client, tok string, id int64, v url.Values) (*http.Response, string) {
		t.Helper()
		_, b := e.get(client, detail)
		m := versionRe.FindStringSubmatch(card(t, b, id))
		if m == nil {
			t.Fatalf("form temuan %d tidak dirender", id)
		}
		v.Set("csrf_token", tok)
		v.Set("version", m[1])
		return e.post(client, fmt.Sprintf("%s/findings/%d/review", detail, id), v)
	}

	// Verifikasi sekaligus dari form kelompok.
	v := url.Values{"csrf_token": {token}, "document_id": {fmt.Sprint(docID)}, "ai_analysis_id": {analysis}, "ai_followed": {"yes"}}
	for _, m := range bulkItemRe.FindAllStringSubmatch(body, -1) {
		v.Add("item", m[1])
	}
	if len(v["item"]) != 2 {
		t.Fatalf("butir kelompok %v", v["item"])
	}
	if resp, _ := e.post(c, detail+"/findings/bulk-verify", v); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bulk tanpa konfirmasi = %d", resp.StatusCode)
	}
	v.Set("confirm", "1")
	if resp, b := e.post(c, detail+"/findings/bulk-verify", v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("bulk = %d %s", resp.StatusCode, section(b, "main"))
	}

	// Koreksi dari panel bukti.
	policy := e.findingID(cl.ID, validation.CodePolicyMismatch)
	if resp, _ := decide(c, token, policy, url.Values{"choice": {"correct:ocr_misread"}, "document_id": {fmt.Sprint(docID)}, "field": {"policy_number"},
		"value": {"POL-DEMO-0001"}, "ai_analysis_id": {analysis}, "ai_followed": {"no"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("koreksi = %d", resp.StatusCode)
	}
	_, body = e.get(c, detail)
	if k := card(t, body, policy); !strings.Contains(k, "POL-DEMO-0009 → <strong>POL-DEMO-0001") || !strings.Contains(k, "memilih tindakan lain dari saran AI") {
		t.Errorf("riwayat koreksi tidak tampil")
	}
	if !strings.Contains(section(body, "detected"), "dikoreksi petugas") {
		t.Error("tabel data terdeteksi harus menampilkan koreksi")
	}
	_, doc := e.get(c, fmt.Sprintf("%s/documents/%d/hasil", detail, docID))
	if !strings.Contains(doc, "POL-DEMO-0009") || !strings.Contains(doc, "Dikoreksi petugas") {
		t.Error("halaman dokumen harus menampilkan nilai asli dan koreksi")
	}

	// Eskalasi satu temuan, sisanya diterima.
	fs, _ := e.q.ListClaimFindings(ctx, cl.ID)
	var missing []db.ValidationFinding
	for _, f := range fs {
		if f.Status == "open" {
			missing = append(missing, f)
		}
	}
	for i, f := range missing {
		choice := "accept:additional_document_requested"
		if i == 0 {
			choice = "escalate:supervisor_opinion_needed"
		}
		if resp, _ := decide(c, token, f.ID, url.Values{"choice": {choice}}); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("keputusan %s = %d", choice, resp.StatusCode)
		}
	}
	esc := missing[0].ID
	if _, body = e.get(c, detail); versionRe.MatchString(card(t, body, esc)) || !strings.Contains(card(t, body, esc), "antrean supervisor") {
		t.Error("officer tidak boleh punya form untuk temuan yang dieskalasi")
	}
	if resp, _ := e.get(c, "/escalations"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("officer membuka antrean = %d", resp.StatusCode)
	}
	sup := e.loggedIn(authz.RoleSupervisor)
	st := e.csrfToken(sup, "/claims")
	if resp, b := e.get(sup, "/escalations"); resp.StatusCode != http.StatusOK || !strings.Contains(b, fmt.Sprintf("/claims/%d#finding-%d", cl.ID, esc)) {
		t.Fatalf("antrean supervisor = %d", resp.StatusCode)
	}
	if resp, _ := decide(sup, st, esc, url.Values{"choice": {"accept:finding_confirmed"}, "note": {"Pendapat uji"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("keputusan supervisor = %d", resp.StatusCode)
	}
	if _, body = e.get(c, detail); !strings.Contains(card(t, body, esc), "Pendapat uji") || !strings.Contains(card(t, body, esc), "(supervisor)") {
		t.Error("officer harus melihat hasil supervisor")
	}

	if resp, _ := e.post(c, detail+"/review/complete", url.Values{"csrf_token": {token}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("complete = %d", resp.StatusCode)
	}
	if got, _ := e.q.GetClaim(ctx, cl.ID); got.Status != "reviewed" {
		t.Fatalf("status %s", got.Status)
	}
	if a := e.allAuditJSON(); strings.Contains(a, "Pendapat uji") || strings.Contains(a, "POL-DEMO-0009") {
		t.Error("audit memuat catatan atau nilai field")
	}
}

func TestReviewRoutesDenied(t *testing.T) {
	e := newEnv(t, nil)
	foreign := e.seedClaim(e.secondOfficer().ID, "POL-DEMO-0002")
	if _, err := e.pool.Exec(context.Background(), `UPDATE claims SET status = 'submitted' WHERE id = $1`, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.srv.val.Run(context.Background(), foreign.ID, validation.TriggerManual); err != nil {
		t.Fatal(err)
	}
	id := e.findingID(foreign.ID, validation.CodeMissingDocument)
	for role, page := range map[authz.Role]string{authz.RoleClaimsOfficer: "/claims", authz.RoleAdmin: "/dashboard"} {
		c := e.loggedIn(role)
		token := e.csrfToken(c, page)
		for _, p := range []string{fmt.Sprintf("findings/%d/review", id), "findings/bulk-verify", "review/complete"} {
			if resp, _ := e.post(c, fmt.Sprintf("/claims/%d/%s", foreign.ID, p), url.Values{"csrf_token": {token}, "choice": {"accept:other"}, "confirm": {"1"}}); resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s %s = %d", role, p, resp.StatusCode)
			}
		}
		if resp, _ := e.get(c, "/escalations"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s /escalations = %d", role, resp.StatusCode)
		}
	}
}
