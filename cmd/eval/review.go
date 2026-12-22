package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/db"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/documents"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/extraction"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/ocr"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/review"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
	"github.com/klaim-sj/ai-insurance-claims-assistant/migrations"
)

// Ringkasan metrik tinjauan petugas (Tahap 7) dari data demo.
//
// OCR, ekstraksi, rule engine, penyimpanan keputusan, dan query metrik
// memakai kode produksi. Yang TIRUAN: petugas (skrip berdasarkan
// expected.json) dan model AI. Angkanya membuktikan perhitungan metrik,
// bukan perilaku petugas atau mutu saran AI.

const reviewSchemaPrefix = "eval_review_"

// reviewDB membuat skema sementara di TEST_DATABASE_URL.
func reviewDB(ctx context.Context) (*pgxpool.Pool, func(), error) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" || url == os.Getenv("DATABASE_URL") {
		return nil, nil, errors.New("TEST_DATABASE_URL wajib diisi dan berbeda dari DATABASE_URL")
	}
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, nil, err
	}
	// Nama unik milik proses ini, sehingga aman dihapus di akhir.
	schema := fmt.Sprintf("%s%d_%d", reviewSchemaPrefix, os.Getpid(), time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close(ctx)
		return nil, nil, err
	}
	var pool *pgxpool.Pool
	cleanup := func() {
		if pool != nil {
			pool.Close()
		}
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			fmt.Fprintln(os.Stderr, "hapus skema sementara gagal:", schema, err)
		}
		admin.Close(context.Background())
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	if pool, err = pgxpool.NewWithConfig(ctx, cfg); err != nil {
		cleanup()
		return nil, nil, err
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := errors.Join(goose.SetDialect("postgres"), goose.Up(sqlDB, ".")); err != nil {
		cleanup()
		return nil, nil, err
	}
	return pool, cleanup, nil
}

// demoModel adalah model AI TIRUAN: saran generik yang sama untuk semua
// temuan, "cocokkan dengan dokumen". Tidak ada panggilan ke layanan luar.
type demoModel struct{}

func (demoModel) Name() string { return aianalysis.DefaultModel }

func (demoModel) Analyze(_ context.Context, req aianalysis.Request) (aianalysis.Response, error) {
	var in aianalysis.Input
	if err := json.Unmarshal(req.UserJSON, &in); err != nil {
		return aianalysis.Response{}, err
	}
	out := aianalysis.Output{Summary: "Ada hal yang perlu ditinjau.", Findings: []aianalysis.OutputFinding{}, DocumentChecks: []aianalysis.OutputDocumentCheck{}}
	for _, f := range in.Findings {
		out.Findings = append(out.Findings, aianalysis.OutputFinding{FindingID: f.FindingID, Explanation: "Bukti perlu diperiksa.",
			RecommendedAction: "Cocokkan dengan pratinjau dokumen.", EvidenceRefs: []int{0}, RequiresHumanReview: true})
	}
	for _, g := range in.ManualChecks {
		out.DocumentChecks = append(out.DocumentChecks, aianalysis.OutputDocumentCheck{DocumentID: g.DocumentID, Explanation: "Ada field yang perlu dicek.",
			RecommendedAction: "Cocokkan dengan pratinjau dokumen.", RequiresHumanReview: true})
	}
	raw, err := json.Marshal(out)
	return aianalysis.Response{Text: string(raw), Model: aianalysis.DefaultModel}, err
}

type demoRun struct {
	pool         *pgxpool.Pool
	q            *db.Queries
	val          *validation.Service
	rev          *review.Service
	ai           *aianalysis.Service
	officer, sup claims.Actor
	docs         int

	claims, decisions int
}

type demoFile struct {
	exp expectedFile
	doc validation.Document
}

func runReview(ctx context.Context, dirs []string, outDir string, timeout time.Duration) error {
	eng := ocr.NewExec(execConfig(timeout, false))
	if err := eng.Check(ctx); err != nil {
		return err
	}
	pool, cleanup, err := reviewDB(ctx)
	if err != nil {
		return err
	}
	defer cleanup()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cs := claims.NewService(pool, logger)
	vs := validation.NewService(pool, cs, logger)
	r := &demoRun{pool: pool, q: db.New(pool), val: vs, rev: review.NewService(pool, cs, vs, logger), ai: aianalysis.NewService(pool, demoModel{}, logger)}
	for _, u := range []struct {
		email string
		role  authz.Role
		dst   *claims.Actor
	}{{"petugas.demo@example.com", authz.RoleClaimsOfficer, &r.officer}, {"supervisor.demo@example.com", authz.RoleSupervisor, &r.sup}} {
		row, err := r.q.UpsertUser(ctx, db.UpsertUserParams{Name: "Demo Terskrip", Email: u.email, PasswordHash: "x", Role: string(u.role)})
		if err != nil {
			return err
		}
		*u.dst = claims.Actor{UserID: row.ID, Role: u.role}
	}

	for _, dir := range dirs {
		raw, err := os.ReadFile(filepath.Join(dir, "expected.json"))
		if err != nil {
			return err
		}
		var exp expectedDoc
		if err := json.Unmarshal(raw, &exp); err != nil {
			return fmt.Errorf("%s: %w", dir, err)
		}
		files, err := readAll(ctx, eng, dir, exp)
		if err != nil {
			return err
		}
		day := exp.EvaluationDate
		if day == "" {
			day = exp.Claim.ReceivedAt
		}
		now, err := time.ParseInLocation(claims.DateLayout, day, claims.Location)
		if err != nil {
			return err
		}
		vs.Now = func() time.Time { return now.Add(12 * time.Hour) }
		for _, sc := range exp.Scenarios {
			c := exp.Claim
			if sc.Claim != nil {
				c = *sc.Claim
			}
			if err := r.scenario(ctx, c, sc, files); err != nil {
				return fmt.Errorf("%s skenario %s: %w", dir, sc.ID, err)
			}
		}
	}
	m, err := r.rev.Metrics(ctx, r.sup)
	if err != nil {
		return err
	}
	return writeReview(newReviewReport(r, dirs, m), outDir)
}

// readAll menjalankan OCR + ekstraksi untuk semua berkas (4 paralel).
func readAll(ctx context.Context, eng *ocr.Exec, dir string, exp expectedDoc) (map[string]demoFile, error) {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		errs []error
		out  = map[string]demoFile{}
		sem  = make(chan struct{}, 4)
	)
	for name, ef := range exp.Files {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			_, vd, err := evalFile(ctx, eng, filepath.Join(dir, name), name, ef, ef.ExpectedUnreadable)
			mu.Lock()
			defer mu.Unlock()
			out[name] = demoFile{ef, vd}
			errs = append(errs, err)
		}()
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

func (r *demoRun) scenario(ctx context.Context, c claimRecord, sc scenario, files map[string]demoFile) error {
	r.claims++
	var claimID int64
	if err := r.pool.QueryRow(ctx, `INSERT INTO claims (claim_number, policy_number, claimant_name, product_type, received_at, status, assigned_to)
		VALUES ($1, $2, $3, $4, $5::date, 'submitted', $6) RETURNING id`,
		fmt.Sprintf("CLM-DEMO-%04d", r.claims), c.PolicyNumber, c.ClaimantName, c.ProductType, c.ReceivedAt, r.officer.UserID).Scan(&claimID); err != nil {
		return err
	}
	byID := map[int64]expectedFile{}
	for _, name := range sc.Upload {
		f, ok := files[name]
		if !ok {
			return fmt.Errorf("berkas %s tidak ada di expected.json", name)
		}
		id, err := r.insertDoc(ctx, claimID, f)
		if err != nil {
			return err
		}
		byID[id] = f.exp
	}
	if _, err := r.val.Run(ctx, claimID, validation.TriggerManual); err != nil {
		return err
	}
	// Tiap putaran memutuskan satu temuan (atau satu kelompok); koreksi dapat
	// mengubah temuan lain, jadi keadaan dibaca ulang.
	for range 100 {
		done, err := r.step(ctx, claimID, byID)
		if err != nil {
			return err
		}
		if done {
			_, err := r.rev.Complete(ctx, r.officer, claimID)
			return err
		}
	}
	return errors.New("temuan tidak habis diputuskan")
}

func (r *demoRun) insertDoc(ctx context.Context, claimID int64, f demoFile) (int64, error) {
	r.docs++
	var id int64
	if err := r.pool.QueryRow(ctx, `INSERT INTO claim_documents (claim_id, document_type, original_name, storage_path, mime_type,
		file_size, checksum, processing_status, uploaded_by, page_count)
		VALUES ($1, $2, 'demo', $3, $4, 1, $5, 'completed', $6, $7) RETURNING id`,
		claimID, f.doc.Type, fmt.Sprintf("demo/%d", r.docs), f.exp.MIMEType, fmt.Sprintf("%064x", r.docs), r.officer.UserID, f.doc.PageCount).Scan(&id); err != nil {
		return 0, err
	}
	if f.doc.Status != "completed" {
		return 0, errors.New("OCR gagal pada berkas demo")
	}
	for _, p := range f.doc.Pages {
		if _, err := r.pool.Exec(ctx, `INSERT INTO ocr_results (document_id, page_number, extracted_text, engine, engine_version, mean_confidence, word_count)
			VALUES ($1, $2, '', $3, 'demo', $4, $5)`, id, p.Number, p.Engine, p.MeanConfidence, p.WordCount); err != nil {
			return 0, err
		}
	}
	for _, x := range f.doc.Fields {
		p := db.InsertExtractedFieldParams{DocumentID: id, FieldKey: x.Key, Status: x.Status, Confidence: x.Confidence, ExtractorVersion: extraction.Version}
		if x.Value != "" {
			p.FieldValue = &x.Value
		}
		if x.Page > 0 {
			n := int32(x.Page)
			p.PageNumber = &n
		}
		if x.Excerpt != "" {
			p.SourceExcerpt = &x.Excerpt
		}
		if x.Reason != "" {
			p.StatusReason = &x.Reason
		}
		if err := r.q.InsertExtractedField(ctx, p); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// misread mencari field bukti yang nilainya berbeda dari isi dokumen.
func misread(f validation.FindingView, docs map[int64]expectedFile) *review.CorrectionInput {
	for _, e := range f.Evidence {
		ef, ok := docs[e.DocumentID]
		if e.Source != validation.SourceDocument || e.Field == "" || !ok || ef.ExpectedUnreadable {
			continue
		}
		raw, ok := ef.Fields[groundTruthKey[ef.DocumentType][extraction.Key(e.Field)]]
		if !ok {
			continue
		}
		want := normalizeExpected(extraction.Key(e.Field), raw)
		if documents.SameValue(extraction.Key(e.Field), e.Value, want) {
			continue
		}
		c := &review.CorrectionInput{DocumentID: e.DocumentID, Field: e.Field, Value: want}
		if e.Field == string(extraction.KeyNIK) && len(want) == 16 {
			c.Value, c.NIKFirst, c.NIKEnd = "", want[:4], want[12:]
		}
		return c
	}
	return nil
}

// sharesName: ada kata nama (≥4 huruf) yang sama di semua bukti nama.
func sharesName(f validation.FindingView) bool {
	count := map[string]int{}
	n := 0
	for _, e := range f.Evidence {
		if e.Field != string(extraction.KeyClaimantName) {
			continue
		}
		n++
		seen := map[string]bool{}
		for _, w := range strings.FieldsFunc(strings.ToLower(e.Value), func(c rune) bool { return c == ' ' || c == '.' || c == ',' }) {
			if len(w) >= 4 && !seen[w] {
				seen[w] = true
				count[w]++
			}
		}
	}
	shared := 0
	for _, c := range count {
		if c == n {
			shared++
		}
	}
	return shared >= 2
}

// step memutuskan satu temuan menurut skrip. true bila tidak ada sisa.
func (r *demoRun) step(ctx context.Context, claimID int64, docs map[int64]expectedFile) (bool, error) {
	p, err := r.val.Findings(ctx, r.officer, claimID)
	if err != nil {
		return false, err
	}
	if p.OpenCount+len(p.Escalated) == 0 {
		return true, nil
	}
	// Seperti di produksi, ringkasan dibuat ulang hanya bila data berubah.
	if _, err := r.ai.Run(ctx, claimID, aianalysis.TriggerManual, 1, 1, "demo"); err != nil {
		return false, err
	}
	ap, err := r.ai.GetPanel(ctx, r.officer, claimID)
	if err != nil {
		return false, err
	}
	rp, err := r.rev.GetPanel(ctx, r.officer, claimID)
	if err != nil {
		return false, err
	}
	choice := func(shown, followed bool) review.AIChoice {
		if !shown || ap.AnalysisID == 0 {
			return review.AIChoice{}
		}
		return review.AIChoice{AnalysisID: ap.AnalysisID, Followed: &followed}
	}
	decide := func(a claims.Actor, f validation.FindingView, d review.Decision, reason string, c *review.CorrectionInput) (bool, error) {
		_, shown := ap.Notes[f.ID]
		if !shown && f.Code == validation.CodeNeedsManualVerification {
			_, shown = ap.GroupNotes[validation.PrimaryDocument(f.Evidence)]
		}
		r.decisions++
		_, err := r.rev.Decide(ctx, a, claimID, review.Request{
			FindingID: f.ID, Version: rp.Items[f.ID].Version, Decision: d, ReasonCode: reason, Correction: c,
			// Saran tiruan: "cocokkan dengan dokumen". Skrip menganggap
			// menerima/mengoreksi = diikuti, mengabaikan/eskalasi = tindakan lain.
			AI: choice(shown, d == review.Accept || d == review.Correct),
		})
		if err != nil {
			err = fmt.Errorf("%s %s: %w", f.Code, d, err)
		}
		return false, err
	}
	for _, f := range p.Escalated {
		return decide(r.sup, f, review.Accept, "finding_confirmed", nil)
	}
	for _, f := range p.Open {
		if c := misread(f, docs); c != nil {
			return decide(r.officer, f, review.Correct, review.ReasonOCRMisread, c)
		}
		switch f.Code {
		case validation.CodeNeedsManualVerification:
			// lewat kelompok di bawah
		case validation.CodeNameMismatch:
			if sharesName(f) {
				return decide(r.officer, f, review.Dismiss, "name_variation", nil)
			}
			return decide(r.officer, f, review.Escalate, "supervisor_opinion_needed", nil)
		case validation.CodeDateInconsistency:
			return decide(r.officer, f, review.Escalate, "supervisor_opinion_needed", nil)
		case validation.CodePolicyMismatch:
			return decide(r.officer, f, review.Accept, "finding_confirmed", nil)
		default: // dokumen/field tidak ada, kualitas rendah
			return decide(r.officer, f, review.Accept, "additional_document_requested", nil)
		}
	}
	for _, g := range p.NMVGroups {
		req := review.BulkRequest{DocumentID: g.DocumentID}
		for _, f := range g.Items {
			if c := misread(f, docs); c != nil {
				return decide(r.officer, f, review.Correct, review.ReasonOCRMisread, c)
			}
			req.Items = append(req.Items, review.BulkItem{FindingID: f.ID, Version: rp.Items[f.ID].Version})
		}
		if g.DocumentID == 0 {
			return decide(r.officer, g.Items[0], review.Accept, review.ReasonVerifiedManual, nil)
		}
		_, shown := ap.GroupNotes[g.DocumentID]
		req.AI = choice(shown, true)
		r.decisions += len(req.Items)
		_, err := r.rev.BulkVerify(ctx, r.officer, claimID, req)
		return false, err
	}
	return false, errors.New("temuan open tidak ditampilkan")
}

type reviewReport struct {
	Note        string             `json:"note"`
	Datasets    []string           `json:"datasets"`
	Claims      int                `json:"claims"`
	Decisions   int                `json:"decisions"`
	Corrections []correctionRow    `json:"human_correction_rate"`
	ByCode      []decisionRow      `json:"decisions_by_finding_code"`
	AI          aiSuggestionReport `json:"ai_suggestions"`
}

type correctionRow struct {
	Field     string   `json:"field"`
	Extracted int64    `json:"extracted"`
	Corrected int64    `json:"corrected"`
	Rate      *float64 `json:"rate"`
}

type decisionRow struct {
	Code     string `json:"finding_code"`
	Accept   int64  `json:"accept"`
	Correct  int64  `json:"correct"`
	Dismiss  int64  `json:"dismiss"`
	Escalate int64  `json:"escalate"`
	Total    int64  `json:"total"`
}

type aiSuggestionReport struct {
	Followed     int64     `json:"followed"`
	Replaced     int64     `json:"replaced"`
	FollowedRate *float64  `json:"followed_rate"`
	ByReason     []aiCount `json:"by_reason"`
}

type aiCount struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason_code"`
	Followed int64  `json:"followed"`
	Replaced int64  `json:"replaced"`
}

const reviewNote = "Data sintetis, petugas TERSKRIP berdasarkan expected.json, dan model AI TIRUAN. " +
	"Angka ini membuktikan bahwa metrik dihitung dengan benar dari alur produksi; angka ini BUKAN ukuran perilaku petugas atau mutu saran AI."

func newReviewReport(r *demoRun, dirs []string, m review.Metrics) reviewReport {
	rep := reviewReport{Note: reviewNote, Datasets: dirs, Claims: r.claims, Decisions: r.decisions}
	for _, c := range m.Corrections {
		rep.Corrections = append(rep.Corrections, correctionRow{c.FieldKey, c.Extracted, c.Corrected, review.Rate(c.Corrected, c.Extracted)})
	}
	for _, d := range m.Decisions {
		rep.ByCode = append(rep.ByCode, decisionRow{d.FindingCode, d.Accepted, d.Corrected, d.Dismissed, d.Escalated, d.Total})
	}
	sort.Slice(rep.ByCode, func(i, j int) bool { return rep.ByCode[i].Code < rep.ByCode[j].Code })
	rep.AI.Followed, rep.AI.Replaced = m.AITotals()
	rep.AI.FollowedRate = review.Rate(rep.AI.Followed, rep.AI.Followed+rep.AI.Replaced)
	for _, a := range m.AI {
		rep.AI.ByReason = append(rep.AI.ByReason, aiCount{a.Decision, a.ReasonCode, a.Followed, a.Replaced})
	}
	return rep
}

func writeReview(rep reviewReport, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "report.json"), append(raw, '\n'), 0o644); err != nil {
		return err
	}
	path := filepath.Join(outDir, "report.md")
	if err := os.WriteFile(path, []byte(reviewMarkdown(rep)), 0o644); err != nil {
		return err
	}
	fmt.Printf("tinjauan: %d klaim, %d keputusan → %s\n", rep.Claims, rep.Decisions, path)
	return nil
}

func reviewMarkdown(rep reviewReport) string {
	var b strings.Builder
	w := func(f string, a ...any) { fmt.Fprintf(&b, f, a...) }
	w("# Metrik tinjauan petugas (Tahap 7)\n\n> **Cara membaca:** %s\n\n", rep.Note)
	w("Dibuat dengan `make eval-review`. Dataset: `%s`. %d klaim demo, %d keputusan.\n\n", strings.Join(rep.Datasets, "`, `"), rep.Claims, rep.Decisions)
	w("## Human correction rate per field\n\nField yang dikoreksi petugas dibagi field yang nilainya terbaca atau diisi lewat koreksi, pada klaim yang sudah ditinjau. ")
	w("Hanya field yang memunculkan temuan yang dapat dikoreksi, jadi salah baca yang lolos dari aturan tidak terhitung.\n\n")
	w("| Field | Field bernilai | Dikoreksi | Rasio |\n|---|---:|---:|---:|\n")
	var ext, cor int64
	for _, c := range rep.Corrections {
		ext += c.Extracted
		cor += c.Corrected
		w("| %s | %d | %d | %s |\n", c.Field, c.Extracted, c.Corrected, pctStr(c.Rate))
	}
	w("| **Total** | %d | %d | %s |\n\n", ext, cor, pctStr(review.Rate(cor, ext)))
	w("## Keputusan per finding_code\n\nSeluruh riwayat dihitung: temuan yang dieskalasi lalu diputuskan supervisor menyumbang dua keputusan.\n\n")
	w("| finding_code | accept | correct | dismiss | escalate | Total |\n|---|---:|---:|---:|---:|---:|\n")
	for _, d := range rep.ByCode {
		cell := func(n int64) string { return fmt.Sprintf("%d (%s)", n, pctStr(review.Rate(n, d.Total))) }
		w("| %s | %s | %s | %s | %s | %d |\n", d.Code, cell(d.Accept), cell(d.Correct), cell(d.Dismiss), cell(d.Escalate), d.Total)
	}
	w("\n## Saran AI: diikuti vs diganti\n\nHanya keputusan yang dibuat saat saran AI tampil. ")
	w("Di laporan ini skrip menganggap menerima/mengoreksi sebagai mengikuti saran, mengabaikan/eskalasi sebagai tindakan lain.\n\n")
	w("Diikuti %d, diganti %d (rasio diikuti %s).\n\n", rep.AI.Followed, rep.AI.Replaced, pctStr(rep.AI.FollowedRate))
	w("| Keputusan | Alasan | Diikuti | Diganti |\n|---|---|---:|---:|\n")
	for _, a := range rep.AI.ByReason {
		w("| %s | %s | %d | %d |\n", a.Decision, review.ReasonLabel(a.Reason), a.Followed, a.Replaced)
	}
	return b.String()
}
