package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/aianalysis"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/audit"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/db"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/documents"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/extraction"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// ErrNotFound: temuan tidak ada atau bukan milik klaim.
var ErrNotFound = errors.New("temuan tidak ditemukan")

// Service mencatat keputusan petugas.
type Service struct {
	pool   *pgxpool.Pool
	q      *db.Queries
	claims *claims.Service
	val    *validation.Service
	log    *slog.Logger
}

// NewService membuat Service.
func NewService(pool *pgxpool.Pool, cs *claims.Service, vs *validation.Service, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{pool: pool, q: db.New(pool), claims: cs, val: vs, log: logger}
}

// AIChoice: saran AI yang tampil saat memutuskan (AnalysisID 0 = tidak ada)
// dan pernyataan petugas apakah saran itu diikuti.
type AIChoice struct {
	AnalysisID int64
	Followed   *bool
}

// Request adalah keputusan atas satu temuan.
type Request struct {
	FindingID int64
	// Version dari Item.Version saat halaman ditampilkan.
	Version    string
	Decision   Decision
	ReasonCode string
	Note       string
	Correction *CorrectionInput // wajib untuk Correct
	AI         AIChoice
}

// BulkItem adalah satu butir verifikasi manual yang tampil di kelompok.
type BulkItem struct {
	FindingID int64
	Version   string
}

// BulkRequest: "semua field dokumen ini sudah dicek".
type BulkRequest struct {
	DocumentID int64
	Items      []BulkItem
	Note       string
	AI         AIChoice
}

// Correction adalah isi review_decisions.correction_json.
type Correction struct {
	DocumentID     int64   `json:"document_id"`
	Field          string  `json:"field"`
	Original       *string `json:"original"` // hasil baca OCR (NIK tersamar)
	OriginalStatus string  `json:"original_status"`
	Corrected      string  `json:"corrected"`
}

// Label field untuk UI.
func (c Correction) Label() string { return extraction.Key(c.Field).Label() }

func (s *Service) deny(ctx context.Context, a claims.Actor, claimID *int64, op string) error {
	entity := audit.EntityClaim
	if claimID == nil {
		entity = audit.EntityRoute
	}
	if err := audit.NewLogger(s.q).Record(ctx, audit.Entry{
		UserID: &a.UserID, EntityType: entity, EntityID: claimID, Action: audit.ActionAccessDenied,
		After: map[string]string{"layer": "service", "operation": op},
	}); err != nil {
		s.log.Error("gagal menulis audit access_denied", "error", err)
	}
	return authz.ErrForbidden
}

// reviewable: status klaim yang temuannya boleh diputuskan.
func reviewable(st claims.Status) bool {
	return st == claims.StatusSubmitted || st == claims.StatusNeedsReview || st == claims.StatusNeedDocuments
}

// lockClaim memeriksa otorisasi dan mengunci klaim (urutan kunci sama dengan
// validasi: klaim lalu temuan).
func lockClaim(ctx context.Context, q *db.Queries, a claims.Actor, claimID int64) error {
	c, err := q.GetClaimForUpdate(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return claims.ErrNotFound
	}
	if err != nil {
		return err
	}
	if !authz.CanAccessClaim(a.Role, a.UserID, c.AssignedTo) {
		return authz.ErrForbidden
	}
	if !reviewable(claims.Status(c.Status)) {
		return ErrClaimNotOpen
	}
	return nil
}

// Decide mencatat keputusan atas satu temuan. Koreksi field, validasi ulang,
// dan pembaruan temuan terkait terjadi dalam satu transaksi.
func (s *Service) Decide(ctx context.Context, a claims.Actor, claimID int64, r Request) (validation.RunResult, error) {
	var run validation.RunResult
	if !authz.Can(a.Role, authz.PermFindingsReview) {
		return run, s.deny(ctx, a, &claimID, "finding_review")
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := lockClaim(ctx, q, a, claimID); err != nil {
			return err
		}
		if err := s.apply(ctx, q, a, claimID, r, nil); err != nil {
			return err
		}
		if r.Decision != Correct {
			return nil
		}
		var err error
		run, err = s.val.RunTx(ctx, tx, claimID, validation.TriggerFieldCorrected)
		return err
	})
	if errors.Is(err, authz.ErrForbidden) {
		return run, s.deny(ctx, a, &claimID, "finding_review")
	}
	if err != nil || r.Decision != Correct {
		return run, err
	}
	return s.val.AfterCommit(ctx, claimID, validation.TriggerFieldCorrected, run)
}

// BulkVerify menyelesaikan butir verifikasi manual satu dokumen: satu
// keputusan accept per temuan, semua atau tidak sama sekali.
func (s *Service) BulkVerify(ctx context.Context, a claims.Actor, claimID int64, r BulkRequest) (int, error) {
	if !authz.Can(a.Role, authz.PermFindingsReview) {
		return 0, s.deny(ctx, a, &claimID, "finding_bulk_verify")
	}
	if len(r.Items) == 0 || r.DocumentID <= 0 {
		return 0, ErrBulk
	}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := lockClaim(ctx, q, a, claimID); err != nil {
			return err
		}
		for _, it := range r.Items {
			if err := s.apply(ctx, q, a, claimID, Request{
				FindingID: it.FindingID, Version: it.Version, Decision: Accept,
				ReasonCode: ReasonVerifiedManual, Note: r.Note, AI: r.AI,
			}, &r.DocumentID); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, authz.ErrForbidden) {
		return 0, s.deny(ctx, a, &claimID, "finding_bulk_verify")
	}
	if err != nil {
		return 0, err
	}
	return len(r.Items), nil
}

// apply memvalidasi dan menyimpan satu keputusan. bulkDoc diisi untuk
// verifikasi sekaligus (hanya butir verifikasi manual open dokumen itu).
func (s *Service) apply(ctx context.Context, q *db.Queries, a claims.Actor, claimID int64, r Request, bulkDoc *int64) error {
	if !validReason(r.Decision, r.ReasonCode) || (r.Decision == Correct) != (r.Correction != nil) {
		return ErrDecision
	}
	resolver := authz.Can(a.Role, authz.PermEscalationsResolve)
	if r.Decision == Escalate && resolver {
		return ErrSelfEscalate
	}
	note, err := normalizeNote(r.Note)
	if err != nil {
		return err
	}
	f, err := q.GetFindingForUpdate(ctx, db.GetFindingForUpdateParams{ID: r.FindingID, ClaimID: claimID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	last, err := q.GetLastReviewDecision(ctx, f.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if version(f, last.ID) != r.Version {
		return ErrStale
	}
	if err := decidable(f.Status, authz.Role(last.ReviewerRole), resolver); err != nil {
		return err
	}
	var ev []validation.Evidence
	if err := json.Unmarshal(f.EvidenceJson, &ev); err != nil {
		return fmt.Errorf("evidence temuan %d: %w", f.ID, err)
	}
	if bulkDoc != nil && (f.Status != "open" || f.FindingCode != validation.CodeNeedsManualVerification ||
		validation.PrimaryDocument(ev) != *bulkDoc) {
		return ErrBulk
	}

	p := db.InsertReviewDecisionParams{
		FindingID: f.ID, ReviewerID: a.UserID, Decision: string(r.Decision), ReasonCode: r.ReasonCode, Note: note,
	}
	if r.AI.AnalysisID != 0 {
		if r.AI.Followed == nil {
			return ErrAIChoice
		}
		if err := checkSuggestion(ctx, q, claimID, r.AI.AnalysisID, f, ev); err != nil {
			return err
		}
		p.AiAnalysisID, p.AiSuggestionFollowed = &r.AI.AnalysisID, r.AI.Followed
	}
	var cor Correction
	if r.Correction != nil {
		if cor, err = buildCorrection(ctx, q, claimID, *r.Correction, ev); err != nil {
			return err
		}
		if p.CorrectionJson, err = json.Marshal(cor); err != nil {
			return err
		}
	}
	d, err := q.InsertReviewDecision(ctx, p)
	if err != nil {
		return fmt.Errorf("simpan keputusan: %w", err)
	}
	if err := q.SetFindingStatus(ctx, db.SetFindingStatusParams{ID: f.ID, Status: statusFor(r.Decision)}); err != nil {
		return err
	}

	after := map[string]any{
		"claim_id": claimID, "finding_code": f.FindingCode, "decision_id": d.ID, "decision": d.Decision,
		"reason_code": d.ReasonCode, "note_provided": note != nil, "previous_status": f.Status,
	}
	if bulkDoc != nil {
		after["bulk"] = true
	}
	if p.AiAnalysisID != nil {
		after["ai_analysis_id"], after["ai_suggestion_followed"] = *p.AiAnalysisID, *p.AiSuggestionFollowed
	}
	if r.Correction != nil {
		after["field"], after["document_id"] = cor.Field, cor.DocumentID
	}
	actions := []string{actionFor(r.Decision)}
	if f.Status == "escalated" {
		actions = []string{audit.ActionEscalationResolved}
		if r.Decision == Correct {
			actions = append(actions, audit.ActionFieldCorrected)
		}
	}
	for _, action := range actions {
		if err := audit.NewLogger(q).Record(ctx, audit.Entry{
			UserID: &a.UserID, EntityType: audit.EntityFinding, EntityID: &f.ID, Action: action, After: after,
		}); err != nil {
			return err
		}
	}
	return nil
}

func statusFor(d Decision) string {
	switch d {
	case Accept:
		return "accepted"
	case Dismiss:
		return "dismissed"
	case Escalate:
		return "escalated"
	}
	// Correct: validasi ulang yang menentukan (resolved bila kondisinya
	// hilang, tetap open bila belum).
	return "open"
}

func actionFor(d Decision) string {
	switch d {
	case Correct:
		return audit.ActionFieldCorrected
	case Escalate:
		return audit.ActionFindingEscalated
	}
	return audit.ActionFindingReviewed
}

// decidable: siapa yang boleh memutuskan temuan pada status saat ini.
// Eskalasi, dan keputusan yang dibuat supervisor, hanya oleh supervisor.
func decidable(status string, lastRole authz.Role, resolver bool) error {
	switch {
	case status == "resolved":
		return ErrFindingResolved
	case status == "escalated" && !resolver:
		return ErrSupervisorOnly
	case status != "open" && !resolver && authz.Can(lastRole, authz.PermEscalationsResolve):
		return ErrSupervisorOnly
	}
	return nil
}

// version mengidentifikasi keadaan temuan yang dilihat petugas.
func version(f db.ValidationFinding, lastDecision int64) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d|%s|%d|", f.ID, f.Status, lastDecision)
	h.Write(f.EvidenceJson)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// checkSuggestion memastikan analisis AI milik klaim dan memuat saran untuk
// temuan ini (atau kelompok dokumennya untuk verifikasi manual).
func checkSuggestion(ctx context.Context, q *db.Queries, claimID, analysisID int64, f db.ValidationFinding, ev []validation.Evidence) error {
	row, err := q.GetClaimAIAnalysis(ctx, db.GetClaimAIAnalysisParams{ID: analysisID, ClaimID: claimID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAIAnalysis
	}
	if err != nil {
		return err
	}
	var out aianalysis.Output
	if err := json.Unmarshal(row.OutputJson, &out); err != nil {
		return err
	}
	doc := validation.PrimaryDocument(ev)
	if slices.ContainsFunc(out.Findings, func(o aianalysis.OutputFinding) bool { return o.FindingID == f.ID }) ||
		(f.FindingCode == validation.CodeNeedsManualVerification && doc != 0 &&
			slices.ContainsFunc(out.DocumentChecks, func(o aianalysis.OutputDocumentCheck) bool { return o.DocumentID == doc })) {
		return nil
	}
	return ErrAIAnalysis
}

func buildCorrection(ctx context.Context, q *db.Queries, claimID int64, in CorrectionInput, ev []validation.Evidence) (Correction, error) {
	i := slices.IndexFunc(ev, func(e validation.Evidence) bool {
		return e.Source == validation.SourceDocument && e.DocumentID == in.DocumentID && e.Field == in.Field && e.Field != ""
	})
	if i < 0 {
		return Correction{}, ErrNotCorrectable
	}
	v, err := in.normalize()
	if err != nil {
		return Correction{}, err
	}
	c := Correction{DocumentID: in.DocumentID, Field: in.Field, Corrected: v, OriginalStatus: string(extraction.StatusNotFound)}
	f, err := q.GetExtractedFieldByKey(ctx, db.GetExtractedFieldByKeyParams{DocumentID: in.DocumentID, FieldKey: in.Field})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return c, err
	}
	if err == nil {
		c.Original, c.OriginalStatus = f.FieldValue, f.Status
	}
	current := ""
	if c.Original != nil {
		current = *c.Original
	}
	prev, err := q.ListFieldCorrections(ctx, claimID)
	if err != nil {
		return c, err
	}
	for _, p := range prev {
		if p.DocumentID == in.DocumentID && p.FieldKey == in.Field {
			current = p.Corrected
		}
	}
	if documents.SameValue(extraction.Key(in.Field), current, v) {
		return c, ErrNoChange
	}
	return c, nil
}

// Complete menandai klaim sudah ditinjau lewat fungsi transisi yang ada.
// Ditolak bila masih ada temuan open/escalated (claims.ReviewIncompleteError).
func (s *Service) Complete(ctx context.Context, a claims.Actor, claimID int64) (db.Claim, error) {
	if !authz.Can(a.Role, authz.PermFindingsReview) {
		return db.Claim{}, s.deny(ctx, a, &claimID, "review_complete")
	}
	return s.claims.TransitionStatus(ctx, a, claimID, claims.StatusReviewed, "")
}

// --- Tampilan ---

// DecisionView adalah satu baris riwayat keputusan.
type DecisionView struct {
	Decision     Decision
	Reason       string
	Note         string
	Reviewer     string
	BySupervisor bool
	At           time.Time
	Correction   *Correction
	// AIFollowed nil bila tidak ada saran AI saat keputusan dibuat.
	AIFollowed *bool
}

// Item melengkapi satu temuan dengan riwayat dan hak memutuskan.
type Item struct {
	Version   string
	CanDecide bool
	History   []DecisionView
}

// Panel adalah data peninjauan satu klaim.
type Panel struct {
	Items map[int64]Item
	// CanReview: klaim dapat ditinjau pengguna ini pada status sekarang.
	CanReview bool
	// ShowComplete: tombol "Tandai sudah ditinjau" ditampilkan; aktif hanya
	// bila Blockers nil.
	ShowComplete bool
	Blockers     *claims.ReviewIncompleteError
	// Decisions: keputusan yang tersedia bagi pengguna (tanpa Correct).
	Decisions []Decision
}

// GetPanel mengembalikan data peninjauan untuk pengguna yang berhak.
func (s *Service) GetPanel(ctx context.Context, a claims.Actor, claimID int64) (Panel, error) {
	p := Panel{Items: map[int64]Item{}}
	if !authz.Can(a.Role, authz.PermClaimsView) {
		return p, s.deny(ctx, a, &claimID, "review_view")
	}
	c, err := s.q.GetClaim(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, claims.ErrNotFound
	}
	if err != nil {
		return p, err
	}
	if !authz.CanAccessClaim(a.Role, a.UserID, c.AssignedTo) {
		return p, s.deny(ctx, a, &claimID, "review_view")
	}
	st := claims.Status(c.Status)
	can := authz.Can(a.Role, authz.PermFindingsReview)
	resolver := authz.Can(a.Role, authz.PermEscalationsResolve)
	p.CanReview = can && reviewable(st)
	p.ShowComplete = can && slices.Contains(claims.UserTransitions(st), claims.StatusReviewed)
	for _, d := range Decisions {
		if d != Correct && (d != Escalate || !resolver) {
			p.Decisions = append(p.Decisions, d)
		}
	}
	if p.Blockers, err = claims.ReviewBlockers(ctx, s.q, claimID); err != nil {
		return p, err
	}

	rows, err := s.q.ListClaimReviewDecisions(ctx, claimID)
	if err != nil {
		return p, err
	}
	history := map[int64][]DecisionView{}
	last := map[int64]db.ListClaimReviewDecisionsRow{}
	for _, r := range rows {
		v := DecisionView{
			Decision: Decision(r.Decision), Reason: ReasonLabel(r.ReasonCode), Reviewer: r.ReviewerName,
			BySupervisor: authz.Role(r.ReviewerRole) == authz.RoleSupervisor, At: r.ReviewedAt, AIFollowed: r.AiSuggestionFollowed,
		}
		if r.Note != nil {
			v.Note = *r.Note
		}
		if r.CorrectionJson != nil {
			v.Correction = &Correction{}
			if err := json.Unmarshal(r.CorrectionJson, v.Correction); err != nil {
				return p, err
			}
		}
		history[r.FindingID] = append(history[r.FindingID], v)
		last[r.FindingID] = r
	}
	fs, err := s.q.ListClaimFindings(ctx, claimID)
	if err != nil {
		return p, err
	}
	for _, f := range fs {
		l := last[f.ID]
		p.Items[f.ID] = Item{
			Version: version(f, l.ID), History: history[f.ID],
			CanDecide: p.CanReview && decidable(f.Status, authz.Role(l.ReviewerRole), resolver) == nil,
		}
	}
	return p, nil
}

// maxEscalations membatasi satu halaman antrean.
const maxEscalations = 200

// Escalations mengembalikan antrean "Perlu pendapat supervisor".
func (s *Service) Escalations(ctx context.Context, a claims.Actor) ([]db.ListEscalationsRow, error) {
	if !authz.Can(a.Role, authz.PermEscalationsResolve) {
		return nil, s.deny(ctx, a, nil, "escalations_list")
	}
	return s.q.ListEscalations(ctx, maxEscalations)
}
