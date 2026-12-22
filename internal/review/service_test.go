package review_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/audit"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/db"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/review"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/testutil"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// Seluruh data SINTETIS (NIK 0000…, @example.com, nama fiktif).

const noteText = "Catatan uji rahasia"

type env struct {
	t                          *testing.T
	pool                       *pgxpool.Pool
	q                          *db.Queries
	claims                     *claims.Service
	val                        *validation.Service
	svc                        *review.Service
	officer, other, sup, admin claims.Actor
	claimID                    int64
	docs                       int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	pool := testutil.DB(t)
	e := &env{t: t, pool: pool, q: db.New(pool)}
	mk := func(name, email string, role authz.Role) claims.Actor {
		u, err := e.q.UpsertUser(ctx, db.UpsertUserParams{Name: name, Email: email, PasswordHash: "x", Role: string(role)})
		if err != nil {
			t.Fatal(err)
		}
		return claims.Actor{UserID: u.ID, Role: role}
	}
	e.officer = mk("Uji Petugas Satu", "petugas1.test@example.com", authz.RoleClaimsOfficer)
	e.other = mk("Uji Petugas Dua", "petugas2.test@example.com", authz.RoleClaimsOfficer)
	e.sup = mk("Uji Supervisor", "supervisor.test@example.com", authz.RoleSupervisor)
	e.admin = mk("Uji Admin", "admin.test@example.com", authz.RoleAdmin)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	e.claims = claims.NewService(pool, logger)
	e.val = validation.NewService(pool, e.claims, logger)
	e.val.Now = func() time.Time { return time.Date(2026, 10, 15, 9, 0, 0, 0, claims.Location) }
	e.svc = review.NewService(pool, e.claims, e.val, logger)
	if err := pool.QueryRow(ctx, `INSERT INTO claims (claim_number, policy_number, claimant_name, product_type, received_at, status, assigned_to)
		VALUES ('CLM-DEMO-0001', 'POL-DEMO-0101', 'Rani Kusuma Dewi', 'Kesehatan (simulasi)', now(), 'submitted', $1) RETURNING id`,
		e.officer.UserID).Scan(&e.claimID); err != nil {
		t.Fatal(err)
	}
	return e
}

type field struct {
	value, status string
	conf          float64
}

func ok(v string) field { return field{v, "found", 97} }

func (e *env) addDoc(docType string, fields map[string]field) int64 {
	e.t.Helper()
	ctx := context.Background()
	e.docs++
	var id int64
	if err := e.pool.QueryRow(ctx, `INSERT INTO claim_documents (claim_id, document_type, original_name, storage_path, mime_type,
		file_size, checksum, processing_status, uploaded_by, page_count)
		VALUES ($1, $2, 'contoh.pdf', $3, 'application/pdf', 100, $4, 'completed', $5, 1) RETURNING id`,
		e.claimID, docType, fmt.Sprintf("x/%d", e.docs), fmt.Sprintf("%064x", e.docs), e.officer.UserID).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.pool.Exec(ctx, `INSERT INTO ocr_results (document_id, page_number, extracted_text, engine, engine_version, mean_confidence, word_count)
		VALUES ($1, 1, 'teks contoh', 'tesseract', 'uji', 90, 50)`, id); err != nil {
		e.t.Fatal(err)
	}
	for k, f := range fields {
		p := db.InsertExtractedFieldParams{DocumentID: id, FieldKey: k, Status: f.status, Confidence: &f.conf, ExtractorVersion: "uji"}
		if f.value != "" {
			page := int32(1)
			p.FieldValue, p.PageNumber = &f.value, &page
		}
		if err := e.q.InsertExtractedField(ctx, p); err != nil {
			e.t.Fatal(err)
		}
	}
	return id
}

// docsSet: set lengkap tanpa temuan; form menimpa field formulir klaim.
func (e *env) docsSet(form map[string]field) (formID, identID int64) {
	f := map[string]field{"claimant_name": ok("Rani Kusuma Dewi"), "policy_number": ok("POL-DEMO-0101"), "event_date": ok("2026-10-10")}
	for k, v := range form {
		f[k] = v
	}
	formID = e.addDoc("formulir_klaim", f)
	identID = e.addDoc("identitas", map[string]field{"claimant_name": ok("Rani Kusuma Dewi"), "nik": ok("0000********0001")})
	e.addDoc("surat_keterangan_medis", map[string]field{"claimant_name": ok("Rani Kusuma Dewi"), "event_date": ok("2026-10-10")})
	e.addDoc("kuitansi", map[string]field{"claimant_name": ok("Rani Kusuma Dewi"), "document_date": ok("2026-10-12"), "amount": ok("2750000")})
	return
}

func (e *env) run() {
	e.t.Helper()
	if _, err := e.val.Run(context.Background(), e.claimID, validation.TriggerManual); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) findings() []db.ValidationFinding {
	e.t.Helper()
	fs, err := e.q.ListClaimFindings(context.Background(), e.claimID)
	if err != nil {
		e.t.Fatal(err)
	}
	return fs
}

func (e *env) byCode(code string) db.ValidationFinding {
	e.t.Helper()
	for _, f := range e.findings() {
		if f.FindingCode == code {
			return f
		}
	}
	e.t.Fatalf("temuan %s tidak ada", code)
	return db.ValidationFinding{}
}

func (e *env) claimStatus() string {
	e.t.Helper()
	c, err := e.q.GetClaim(context.Background(), e.claimID)
	if err != nil {
		e.t.Fatal(err)
	}
	return c.Status
}

func (e *env) panel(a claims.Actor) review.Panel {
	e.t.Helper()
	p, err := e.svc.GetPanel(context.Background(), a, e.claimID)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) req(id int64, d review.Decision, reason string) review.Request {
	return review.Request{FindingID: id, Version: e.panel(e.sup).Items[id].Version, Decision: d, ReasonCode: reason}
}

func (e *env) decide(a claims.Actor, r review.Request) error {
	_, err := e.svc.Decide(context.Background(), a, e.claimID, r)
	return err
}

func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) audits(action string) int {
	return e.count(`SELECT count(*) FROM audit_logs WHERE action = $1`, action)
}

func TestDecisionsSetStatusAndAppendHistory(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	id := e.byCode(validation.CodePolicyMismatch).ID

	r := e.req(id, review.Accept, "finding_confirmed")
	r.Note = noteText
	e.must(e.decide(e.officer, r))
	if s := e.byCode(validation.CodePolicyMismatch).Status; s != "accepted" {
		t.Fatalf("accept → %s", s)
	}
	// Versi lama (halaman usang) ditolak dan tidak menambah riwayat.
	if err := e.decide(e.officer, r); !errors.Is(err, review.ErrStale) {
		t.Fatalf("versi usang: %v", err)
	}
	e.must(e.decide(e.officer, e.req(id, review.Dismiss, "other")))
	if s := e.byCode(validation.CodePolicyMismatch).Status; s != "dismissed" {
		t.Fatalf("dismiss → %s", s)
	}
	h := e.panel(e.officer).Items[id].History
	if len(h) != 2 || h[0].Decision != review.Accept || h[0].Note != noteText || h[1].Decision != review.Dismiss || h[0].Reviewer != "Uji Petugas Satu" {
		t.Fatalf("riwayat %+v", h)
	}
	// Append-only di tingkat database.
	for _, sql := range []string{`UPDATE review_decisions SET reason_code = 'other'`, `DELETE FROM review_decisions`} {
		if _, err := e.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// Validasi ulang tanpa perubahan data tidak mengubah keputusan.
	e.run()
	if s := e.byCode(validation.CodePolicyMismatch).Status; s != "dismissed" {
		t.Fatalf("validasi ulang mengubah keputusan: %s", s)
	}
	if e.audits(audit.ActionFindingReviewed) != 2 {
		t.Fatal("audit finding_reviewed harus 2")
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE after_json::text LIKE '%' || $1 || '%'`, noteText); n != 0 {
		t.Fatal("isi catatan masuk audit")
	}
}

func TestInvalidDecisionsRejected(t *testing.T) {
	e := newEnv(t)
	formID, _ := e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	id := e.byCode(validation.CodePolicyMismatch).ID
	base := e.req(id, review.Accept, "finding_confirmed")
	mod := func(f func(*review.Request)) review.Request { r := base; f(&r); return r }
	cor := func(c review.CorrectionInput) review.Request {
		return mod(func(r *review.Request) {
			r.Decision, r.ReasonCode, r.Correction = review.Correct, review.ReasonOCRMisread, &c
		})
	}
	for name, c := range map[string]struct {
		r    review.Request
		want error
	}{
		"keputusan asing":      {mod(func(r *review.Request) { r.Decision = "approve" }), review.ErrDecision},
		"alasan asing":         {mod(func(r *review.Request) { r.ReasonCode = "teks bebas" }), review.ErrDecision},
		"alasan tak cocok":     {mod(func(r *review.Request) { r.ReasonCode = "supervisor_opinion_needed" }), review.ErrDecision},
		"koreksi tanpa nilai":  {mod(func(r *review.Request) { r.Decision, r.ReasonCode = review.Correct, review.ReasonOCRMisread }), review.ErrDecision},
		"catatan berisi NIK":   {mod(func(r *review.Request) { r.Note = "0000010101900001" }), review.ErrNotePII},
		"analisis AI karangan": {mod(func(r *review.Request) { y := true; r.AI = review.AIChoice{AnalysisID: 99, Followed: &y} }), review.ErrAIAnalysis},
		"field bukan bukti":    {cor(review.CorrectionInput{DocumentID: formID, Field: "claimant_name", Value: "Uji Lain"}), review.ErrNotCorrectable},
		"dokumen bukan bukti":  {cor(review.CorrectionInput{DocumentID: 9999, Field: "policy_number", Value: "POL-DEMO-0101"}), review.ErrNotCorrectable},
		"nilai koreksi sama":   {cor(review.CorrectionInput{DocumentID: formID, Field: "policy_number", Value: "pol-demo-0109"}), review.ErrNoChange},
		"temuan tidak ada":     {mod(func(r *review.Request) { r.FindingID = 9999 }), review.ErrNotFound},
	} {
		if err := e.decide(e.officer, c.r); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, harap %v", name, err, c.want)
		}
	}
	if n := e.count(`SELECT count(*) FROM review_decisions`); n != 0 {
		t.Fatalf("keputusan tidak sah tersimpan: %d", n)
	}
}

// TC-06: nilai koreksi, alasan, user, dan waktu tercatat; nilai asli tetap;
// validasi ulang memperbarui temuan terkait.
func TestCorrectionTriggersRevalidation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var after validation.RunResult
	e.val.AfterRun = func(_ context.Context, _ int64, r validation.RunResult) error { after = r; return nil }
	formID, _ := e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	id := e.byCode(validation.CodePolicyMismatch).ID
	correct := func(v string) {
		t.Helper()
		r := e.req(id, review.Correct, review.ReasonOCRMisread)
		r.Correction = &review.CorrectionInput{DocumentID: formID, Field: "policy_number", Value: v}
		e.must(e.decide(e.officer, r))
	}

	// Koreksi yang masih berbeda: temuan tetap perlu ditinjau, bukti baru.
	correct("POL-DEMO-0108")
	f := e.byCode(validation.CodePolicyMismatch)
	if f.Status != "open" || !strings.Contains(string(f.EvidenceJson), "POL-DEMO-0108") || !strings.Contains(string(f.EvidenceJson), validation.NoteCorrected) {
		t.Fatalf("setelah koreksi: %s %s", f.Status, f.EvidenceJson)
	}
	// Koreksi yang cocok: kondisi hilang.
	correct("POL-DEMO-0101")
	if f = e.byCode(validation.CodePolicyMismatch); f.Status != "resolved" {
		t.Fatalf("status %s, harap resolved", f.Status)
	}
	if after.Resolved != 1 {
		t.Fatalf("langkah setelah validasi tidak dipanggil: %+v", after)
	}
	h := e.panel(e.officer).Items[id].History
	if len(h) != 2 || *h[1].Correction.Original != "POL-DEMO-0109" || h[1].Correction.Corrected != "POL-DEMO-0101" ||
		h[1].Reason != "OCR salah baca" || h[1].Reviewer == "" || h[1].At.IsZero() {
		t.Fatalf("riwayat koreksi %+v", h)
	}
	raw, err := e.q.GetExtractedFieldByKey(ctx, db.GetExtractedFieldByKeyParams{DocumentID: formID, FieldKey: "policy_number"})
	if err != nil || *raw.FieldValue != "POL-DEMO-0109" {
		t.Fatalf("nilai asli berubah: %v %v", raw.FieldValue, err)
	}
	// OCR ulang mengganti extracted_fields; koreksi tetap berlaku.
	if _, err := e.pool.Exec(ctx, `UPDATE extracted_fields SET field_value = 'POL-DEMO-0777' WHERE document_id = $1 AND field_key = 'policy_number'`, formID); err != nil {
		t.Fatal(err)
	}
	e.run()
	if f = e.byCode(validation.CodePolicyMismatch); f.Status != "resolved" {
		t.Fatalf("koreksi hilang setelah OCR ulang: %s", f.Status)
	}
	if e.audits(audit.ActionFieldCorrected) != 2 {
		t.Fatal("audit field_corrected harus 2")
	}
	if n := e.count(`SELECT count(*) FROM audit_logs WHERE after_json::text LIKE '%POL-DEMO%'`); n != 0 {
		t.Fatal("nilai koreksi masuk audit")
	}
}

func TestCorrectionUpdatesOtherFindings(t *testing.T) {
	e := newEnv(t)
	formID, _ := e.docsSet(map[string]field{"claimant_name": {"Rani Kusuma Dewi", "uncertain", 40}, "event_date": ok("2026-10-10")})
	e.run()
	nmv := e.byCode(validation.CodeNeedsManualVerification)
	r := e.req(nmv.ID, review.Correct, review.ReasonOCRMisread)
	r.Correction = &review.CorrectionInput{DocumentID: formID, Field: "claimant_name", Value: "Budi Contoh Fiktif"}
	e.must(e.decide(e.officer, r))
	if s := e.byCode(validation.CodeNeedsManualVerification).Status; s != "resolved" {
		t.Fatalf("NMV %s", s)
	}
	// Nilai koreksi dianggap pasti, sehingga kini terbaca sebagai perbedaan nama.
	if s := e.byCode(validation.CodeNameMismatch).Status; s != "open" {
		t.Fatalf("NAME_MISMATCH %s", s)
	}
}

func TestNIKCorrectionStaysMasked(t *testing.T) {
	e := newEnv(t)
	_, identID := e.docsSet(nil)
	if _, err := e.pool.Exec(context.Background(), `UPDATE extracted_fields SET status = 'uncertain', field_value = NULL WHERE document_id = $1 AND field_key = 'nik'`, identID); err != nil {
		t.Fatal(err)
	}
	e.run()
	r := e.req(e.byCode(validation.CodeNeedsManualVerification).ID, review.Correct, review.ReasonOCRMisread)
	r.Correction = &review.CorrectionInput{DocumentID: identID, Field: "nik", Value: "0000010101900001"}
	if err := e.decide(e.officer, r); err == nil {
		t.Fatal("NIK utuh harus ditolak")
	}
	r.Correction = &review.CorrectionInput{DocumentID: identID, Field: "nik", NIKFirst: "0000", NIKEnd: "0001"}
	e.must(e.decide(e.officer, r))
	if n := e.count(`SELECT count(*) FROM review_decisions WHERE correction_json->>'corrected' = '0000********0001'`); n != 1 {
		t.Fatal("koreksi NIK harus tersimpan tersamar")
	}
	// Pertahanan berlapis di database.
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO review_decisions (finding_id, reviewer_id, decision, reason_code, correction_json)
		SELECT finding_id, reviewer_id, 'correct', 'other', '{"document_id":1,"field":"nik","corrected":"0000010101900001"}' FROM review_decisions LIMIT 1`); err == nil {
		t.Fatal("CHECK database harus menolak NIK utuh")
	}
}

// Keputusan lama tidak menutupi perbedaan baru.
func TestChangedEvidenceReopensDecision(t *testing.T) {
	for _, d := range []struct {
		decision review.Decision
		reason   string
	}{{review.Accept, "finding_confirmed"}, {review.Dismiss, "other"}} {
		t.Run(string(d.decision), func(t *testing.T) {
			e := newEnv(t)
			formID, _ := e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
			e.run()
			id := e.byCode(validation.CodePolicyMismatch).ID
			e.must(e.decide(e.officer, e.req(id, d.decision, d.reason)))
			if _, err := e.svc.Complete(context.Background(), e.officer, e.claimID); err != nil {
				t.Fatal(err)
			}
			if _, err := e.pool.Exec(context.Background(), `UPDATE extracted_fields SET field_value = 'POL-DEMO-0555' WHERE document_id = $1 AND field_key = 'policy_number'`, formID); err != nil {
				t.Fatal(err)
			}
			e.run()
			f := e.byCode(validation.CodePolicyMismatch)
			if f.Status != "open" || len(e.panel(e.officer).Items[id].History) != 1 {
				t.Fatalf("status %s", f.Status)
			}
			if s := e.claimStatus(); s != "needs_review" {
				t.Fatalf("klaim %s, harap needs_review", s)
			}
			if n := e.count(`SELECT count(*) FROM audit_logs WHERE after_json->>'reason' = 'evidence_changed'`); n != 1 {
				t.Fatal("pembukaan ulang harus tercatat")
			}
		})
	}
}

func TestBulkVerifyManualChecks(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	u := func(v string) field { return field{v, "uncertain", 40} }
	formID, identID := e.docsSet(map[string]field{"claimant_name": u("Rani Kusuma Dewi"), "policy_number": u("POL-DEMO-0101"), "event_date": u("2026-10-10")})
	if _, err := e.pool.Exec(ctx, `UPDATE extracted_fields SET status = 'uncertain' WHERE document_id = $1 AND field_key = 'nik'`, identID); err != nil {
		t.Fatal(err)
	}
	e.run()
	p, err := e.val.Findings(ctx, e.officer, e.claimID)
	if err != nil || len(p.NMVGroups) != 2 || p.NMVGroups[0].DocumentID != formID || p.NMVGroups[0].Count() != 3 {
		t.Fatalf("kelompok %+v %v", p.NMVGroups, err)
	}
	items := func(g validation.PanelNMVGroup) (out []review.BulkItem) {
		rp := e.panel(e.officer)
		for _, f := range g.Items {
			out = append(out, review.BulkItem{FindingID: f.ID, Version: rp.Items[f.ID].Version})
		}
		return
	}
	// Semua atau tidak sama sekali: satu butir dokumen lain membatalkan semuanya.
	mixed := append(items(p.NMVGroups[0]), items(p.NMVGroups[1])...)
	if _, err := e.svc.BulkVerify(ctx, e.officer, e.claimID, review.BulkRequest{DocumentID: formID, Items: mixed}); !errors.Is(err, review.ErrBulk) {
		t.Fatalf("campuran dokumen: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM review_decisions`); n != 0 {
		t.Fatalf("tersimpan sebagian: %d", n)
	}
	n, err := e.svc.BulkVerify(ctx, e.officer, e.claimID, review.BulkRequest{DocumentID: formID, Items: items(p.NMVGroups[0])})
	if err != nil || n != 3 {
		t.Fatalf("bulk %d %v", n, err)
	}
	if n := e.count(`SELECT count(DISTINCT finding_id) FROM review_decisions WHERE decision = 'accept' AND reason_code = 'verified_manual'`); n != 3 {
		t.Fatalf("harus satu keputusan per temuan: %d", n)
	}
	p, _ = e.val.Findings(ctx, e.officer, e.claimID)
	if p.OpenCount != 1 || len(p.NMVGroups) != 1 || p.NMVGroups[0].DocumentID != identID {
		t.Fatalf("sisa open %d", p.OpenCount)
	}
}

func TestBulkVerifyRejectsConcreteFinding(t *testing.T) {
	e := newEnv(t)
	formID, _ := e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	r := e.req(e.byCode(validation.CodePolicyMismatch).ID, review.Accept, "other")
	if _, err := e.svc.BulkVerify(context.Background(), e.officer, e.claimID, review.BulkRequest{
		DocumentID: formID, Items: []review.BulkItem{{FindingID: r.FindingID, Version: r.Version}}}); !errors.Is(err, review.ErrBulk) {
		t.Fatalf("temuan konkret lewat bulk: %v", err)
	}
}

func TestCompleteBlockedUntilAllDecided(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	id := e.byCode(validation.CodePolicyMismatch).ID
	blocked := func(open, esc, docs int64) {
		t.Helper()
		// Tombol khusus maupun form ubah status biasa sama-sama ditolak.
		_, err1 := e.svc.Complete(ctx, e.officer, e.claimID)
		_, err2 := e.claims.TransitionStatus(ctx, e.sup, e.claimID, claims.StatusReviewed, "")
		for _, err := range []error{err1, err2} {
			var ri *claims.ReviewIncompleteError
			if !errors.As(err, &ri) || ri.Open != open || ri.Escalated != esc || ri.PendingDocuments != docs {
				t.Fatalf("harap ditolak %d/%d/%d, dapat %v", open, esc, docs, err)
			}
		}
		if e.panel(e.officer).Blockers == nil {
			t.Fatal("tombol harus nonaktif")
		}
	}
	blocked(1, 0, 0)
	e.must(e.decide(e.officer, e.req(id, review.Escalate, "supervisor_opinion_needed")))
	blocked(0, 1, 0)
	e.must(e.decide(e.sup, e.req(id, review.Accept, "finding_confirmed")))
	if _, err := e.pool.Exec(ctx, `UPDATE claim_documents SET processing_status = 'queued' WHERE id = (SELECT max(id) FROM claim_documents)`); err != nil {
		t.Fatal(err)
	}
	blocked(0, 0, 1)
	if _, err := e.pool.Exec(ctx, `UPDATE claim_documents SET processing_status = 'completed'`); err != nil {
		t.Fatal(err)
	}
	if e.panel(e.officer).Blockers != nil {
		t.Fatal("tombol harus aktif")
	}
	if _, err := e.svc.Complete(ctx, e.officer, e.claimID); err != nil {
		t.Fatal(err)
	}
	if e.claimStatus() != "reviewed" || e.audits(audit.ActionClaimReviewCompleted) != 1 ||
		e.count(`SELECT count(*) FROM claim_status_histories WHERE new_status = 'reviewed' AND changed_by = $1`, e.officer.UserID) != 1 {
		t.Fatal("transisi, riwayat, atau audit tidak lengkap")
	}
	// Setelah ditinjau, keputusan terkunci.
	if err := e.decide(e.sup, e.req(id, review.Dismiss, "other")); !errors.Is(err, review.ErrClaimNotOpen) {
		t.Fatalf("keputusan setelah reviewed: %v", err)
	}
}

// Klaim tanpa temuan karena belum pernah divalidasi (mis. dokumen diunggah
// saat draft) tidak boleh dianggap sudah ditinjau.
func TestCompleteRequiresCurrentValidation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.docsSet(nil)
	refused := func() {
		t.Helper()
		var ri *claims.ReviewIncompleteError
		if _, err := e.svc.Complete(ctx, e.officer, e.claimID); !errors.As(err, &ri) || !ri.NotValidated || !strings.Contains(ri.Error(), "validasi belum dijalankan") {
			t.Fatalf("harap ditolak karena belum divalidasi: %v", err)
		}
	}
	refused()
	e.run()
	// Dokumen selesai diproses setelah validasi terakhir.
	if _, err := e.pool.Exec(ctx, `UPDATE claim_documents SET processed_at = now() WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	refused()
	e.run()
	if _, err := e.svc.Complete(ctx, e.officer, e.claimID); err != nil {
		t.Fatal(err)
	}
}

func TestEscalationToSupervisor(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	formID, _ := e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	id := e.byCode(validation.CodePolicyMismatch).ID
	if err := e.decide(e.sup, e.req(id, review.Escalate, "supervisor_opinion_needed")); !errors.Is(err, review.ErrSelfEscalate) {
		t.Fatalf("supervisor eskalasi: %v", err)
	}
	r := e.req(id, review.Escalate, "supervisor_opinion_needed")
	r.Note = noteText
	e.must(e.decide(e.officer, r))
	q, err := e.svc.Escalations(ctx, e.sup)
	if err != nil || len(q) != 1 || q[0].FindingID != id || *q[0].Note != noteText || q[0].EscalatedBy != "Uji Petugas Satu" {
		t.Fatalf("antrean %+v %v", q, err)
	}
	// Officer tidak bisa memutuskan temuan yang dieskalasi.
	if e.panel(e.officer).Items[id].CanDecide {
		t.Fatal("officer tidak boleh melihat form keputusan")
	}
	if err := e.decide(e.officer, e.req(id, review.Dismiss, "other")); !errors.Is(err, review.ErrSupervisorOnly) {
		t.Fatalf("officer memutuskan eskalasi: %v", err)
	}
	// Kondisi hilang pun, temuan tetap menunggu supervisor.
	if _, err := e.pool.Exec(ctx, `UPDATE extracted_fields SET field_value = 'POL-DEMO-0101' WHERE document_id = $1 AND field_key = 'policy_number'`, formID); err != nil {
		t.Fatal(err)
	}
	e.run()
	if s := e.byCode(validation.CodePolicyMismatch).Status; s != "escalated" {
		t.Fatalf("eskalasi hilang dari antrean: %s", s)
	}
	r = e.req(id, review.Dismiss, "other")
	r.Note = "Pendapat supervisor uji"
	e.must(e.decide(e.sup, r))
	if q, _ = e.svc.Escalations(ctx, e.sup); len(q) != 0 {
		t.Fatal("antrean harus kosong")
	}
	h := e.panel(e.officer).Items[id].History
	if len(h) != 2 || !h[1].BySupervisor || h[1].Note != "Pendapat supervisor uji" {
		t.Fatalf("officer harus melihat hasil supervisor: %+v", h)
	}
	if err := e.decide(e.officer, e.req(id, review.Accept, "other")); !errors.Is(err, review.ErrSupervisorOnly) {
		t.Fatalf("officer menimpa supervisor: %v", err)
	}
	if e.audits(audit.ActionFindingEscalated) != 1 || e.audits(audit.ActionEscalationResolved) != 1 {
		t.Fatal("audit eskalasi tidak lengkap")
	}
}

func TestAccessDenied(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109")})
	e.run()
	r := e.req(e.byCode(validation.CodePolicyMismatch).ID, review.Accept, "other")
	want := 0
	for _, a := range []claims.Actor{e.other, e.admin} {
		_, err1 := e.svc.Decide(ctx, a, e.claimID, r)
		_, err2 := e.svc.BulkVerify(ctx, a, e.claimID, review.BulkRequest{DocumentID: 1, Items: []review.BulkItem{{FindingID: r.FindingID, Version: r.Version}}})
		_, err3 := e.svc.Complete(ctx, a, e.claimID)
		_, err4 := e.svc.GetPanel(ctx, a, e.claimID)
		_, err5 := e.svc.Escalations(ctx, a)
		for i, err := range []error{err1, err2, err3, err4, err5} {
			if !errors.Is(err, authz.ErrForbidden) {
				t.Errorf("%s operasi %d: %v", a.Role, i+1, err)
			}
			want++
		}
	}
	if n := e.audits(audit.ActionAccessDenied); n != want {
		t.Fatalf("access_denied %d, harap %d", n, want)
	}
	if _, err := e.svc.Escalations(ctx, e.officer); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("officer membuka antrean: %v", err)
	}
	if _, err := e.svc.Metrics(ctx, e.officer); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("officer membuka metrik: %v", err)
	}
	if n := e.count(`SELECT count(*) FROM review_decisions`); n != 0 {
		t.Fatal("keputusan tanpa hak tersimpan")
	}
	e.must(e.decide(e.sup, r)) // supervisor: semua klaim tim
}

// stubModel menjelaskan setiap temuan dan kelompok.
type stubModel struct{ calls int }

func (*stubModel) Name() string { return aianalysis.DefaultModel }
func (m *stubModel) Analyze(_ context.Context, req aianalysis.Request) (aianalysis.Response, error) {
	m.calls++
	var in aianalysis.Input
	if err := json.Unmarshal(req.UserJSON, &in); err != nil {
		return aianalysis.Response{}, err
	}
	out := aianalysis.Output{Summary: "Ada hal yang perlu ditinjau.", Findings: []aianalysis.OutputFinding{}, DocumentChecks: []aianalysis.OutputDocumentCheck{}}
	for _, f := range in.Findings {
		out.Findings = append(out.Findings, aianalysis.OutputFinding{FindingID: f.FindingID, Explanation: "Penjelasan uji.",
			RecommendedAction: "Cocokkan dengan pratinjau dokumen.", EvidenceRefs: []int{0}, RequiresHumanReview: true})
	}
	for _, g := range in.ManualChecks {
		out.DocumentChecks = append(out.DocumentChecks, aianalysis.OutputDocumentCheck{DocumentID: g.DocumentID, Explanation: "Penjelasan uji.",
			RecommendedAction: "Verifikasi manual dokumen ini.", RequiresHumanReview: true})
	}
	raw, _ := json.Marshal(out)
	return aianalysis.Response{Text: string(raw), Model: aianalysis.DefaultModel}, nil
}

func TestAISuggestionLinkedAndMetrics(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	formID, identID := e.docsSet(map[string]field{"policy_number": ok("POL-DEMO-0109"), "claimant_name": ok("Budi Contoh Fiktif")})
	if _, err := e.pool.Exec(ctx, `UPDATE extracted_fields SET status = 'uncertain' WHERE document_id = $1 AND field_key = 'nik'`, identID); err != nil {
		t.Fatal(err)
	}
	e.run()
	model := &stubModel{}
	ai := aianalysis.NewService(e.pool, model, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if r, err := ai.Run(ctx, e.claimID, aianalysis.TriggerManual, 1, 1, "job:uji"); err != nil || !r.Completed {
		t.Fatalf("analisis %+v %v", r, err)
	}
	p, err := ai.GetPanel(ctx, e.officer, e.claimID)
	if err != nil || p.AnalysisID == 0 {
		t.Fatalf("panel %+v %v", p, err)
	}
	yes, no := true, false
	r := e.req(e.byCode(validation.CodePolicyMismatch).ID, review.Accept, "finding_confirmed")
	r.AI = review.AIChoice{AnalysisID: p.AnalysisID}
	if err := e.decide(e.officer, r); !errors.Is(err, review.ErrAIChoice) {
		t.Fatalf("pilihan saran wajib: %v", err)
	}
	r.AI.Followed = &yes
	e.must(e.decide(e.officer, r))

	// Keputusan tidak membuat ringkasan usang dan tidak memicu model lagi.
	p2, err := ai.GetPanel(ctx, e.officer, e.claimID)
	if err != nil || p2.Stale || p2.AnalysisID != p.AnalysisID || len(p2.Notes) != len(p.Notes) {
		t.Fatalf("saran AI hilang setelah keputusan: %+v %v", p2, err)
	}
	if res, err := ai.Run(ctx, e.claimID, aianalysis.TriggerManual, 1, 1, "job:uji2"); err != nil || res.Skipped == "" || model.calls != 1 {
		t.Fatalf("model dipanggil ulang: %+v %v", res, err)
	}

	r = e.req(e.byCode(validation.CodeNeedsManualVerification).ID, review.Accept, review.ReasonVerifiedManual)
	r.AI = review.AIChoice{AnalysisID: p.AnalysisID, Followed: &yes} // saran kelompok dokumen
	e.must(e.decide(e.officer, r))
	r = e.req(e.byCode(validation.CodeNameMismatch).ID, review.Correct, review.ReasonOCRMisread)
	r.AI = review.AIChoice{AnalysisID: p.AnalysisID, Followed: &no}
	r.Correction = &review.CorrectionInput{DocumentID: formID, Field: "claimant_name", Value: "Rani Kusuma Dewi"}
	e.must(e.decide(e.officer, r))
	h := e.panel(e.officer).Items[r.FindingID].History
	if h[0].AIFollowed == nil || *h[0].AIFollowed {
		t.Fatalf("pilihan terhadap saran AI harus tampil: %+v", h)
	}
	// Data berubah karena koreksi: ringkasan lama memang usang.
	if p2, _ = ai.GetPanel(ctx, e.officer, e.claimID); !p2.Stale {
		t.Fatal("ringkasan harus usang setelah koreksi")
	}

	// Sebelum klaim ditinjau, field belum masuk penyebut koreksi.
	m, err := e.svc.Metrics(ctx, e.admin)
	if err != nil || len(m.Corrections) != 0 {
		t.Fatalf("metrik %+v %v", m, err)
	}
	if _, err := e.svc.Complete(ctx, e.officer, e.claimID); err != nil {
		t.Fatal(err)
	}
	if m, err = e.svc.Metrics(ctx, e.sup); err != nil {
		t.Fatal(err)
	}
	if f, x := m.AITotals(); f != 2 || x != 1 {
		t.Fatalf("saran diikuti %d diganti %d", f, x)
	}
	for _, c := range m.Corrections {
		if c.FieldKey == "claimant_name" && (c.Extracted != 4 || c.Corrected != 1) || c.FieldKey != "claimant_name" && c.Corrected != 0 {
			t.Fatalf("koreksi %+v", c)
		}
	}
	for _, d := range m.Decisions {
		if d.Total != 1 || (d.FindingCode == validation.CodeNameMismatch) != (d.Corrected == 1) {
			t.Fatalf("keputusan %+v", d)
		}
	}
}
