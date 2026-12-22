package aianalysis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/audit"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/db"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/validation"
)

// Pemicu analisis (dicatat di audit).
const (
	TriggerValidation = "validation_completed"
	TriggerManual     = "manual"
)

// Error domain.
var (
	ErrNotFound    = errors.New("klaim tidak ditemukan")
	ErrDisabled    = errors.New("ringkasan AI tidak aktif di server ini")
	ErrNoFindings  = errors.New("tidak ada temuan terbuka untuk diringkas")
	ErrClaimClosed = errors.New("klaim sudah ditutup")
)

// Queue memasukkan job analisis.
type Queue interface {
	EnqueueAIAnalysis(ctx context.Context, claimID int64, trigger string) error
}

// Service menjalankan dan menampilkan analisis AI.
type Service struct {
	pool  *pgxpool.Pool
	q     *db.Queries
	model Model // nil = AI nonaktif
	queue Queue
	log   *slog.Logger
}

// NewService membuat Service. model nil berarti fitur AI nonaktif.
func NewService(pool *pgxpool.Pool, model Model, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{pool: pool, q: db.New(pool), model: model, log: logger}
}

// SetQueue memasang antrean job.
func (s *Service) SetQueue(q Queue) { s.queue = q }

// Enabled melaporkan apakah fitur AI aktif.
func (s *Service) Enabled() bool { return s.model != nil }

// RunResult meringkas satu proses analisis.
type RunResult struct {
	Skipped    string // alasan dilewati; kosong bila dijalankan
	AnalysisID int64
	Completed  bool
}

func (s *Service) loadFindings(ctx context.Context, claimID int64) ([]FindingSource, error) {
	rows, err := s.q.ListFindingsForAI(ctx, claimID)
	if err != nil {
		return nil, err
	}
	out := make([]FindingSource, 0, len(rows))
	for _, r := range rows {
		f := FindingSource{ID: r.ID, Code: r.FindingCode, Severity: r.Severity, Message: r.Message, Fingerprint: r.Fingerprint}
		if err := json.Unmarshal(r.EvidenceJson, &f.Evidence); err != nil {
			return nil, fmt.Errorf("evidence temuan %d: %w", r.ID, err)
		}
		out = append(out, f)
	}
	return out, nil
}

func (s *Service) build(ctx context.Context, c db.Claim) (Built, int, error) {
	fs, err := s.loadFindings(ctx, c.ID)
	if err != nil {
		return Built{}, 0, err
	}
	if len(fs) == 0 {
		return Built{}, 0, nil
	}
	b, err := BuildInput(s.model.Name(), ClaimSource{
		ProductType: c.ProductType, ClaimantName: c.ClaimantName, PolicyNumber: c.PolicyNumber,
	}, fs)
	return b, len(fs), err
}

// LeaseDuration: lama baris 'running' dianggap milik job yang
// menjalankannya. Lebih panjang dari batas waktu satu percobaan job.
const LeaseDuration = 10 * time.Minute

// Run menjalankan satu analisis (oleh sistem/worker). Idempoten: input yang
// sama (hash sama) yang sudah completed, atau sedang dijalankan job lain
// dengan lease aktif, tidak dianalisis ulang. leaseToken mengidentifikasi
// job (percobaan ulang job yang sama boleh melanjutkan barisnya). Status
// klaim TIDAK diubah. Error retryable dikembalikan agar job diulang River.
func (s *Service) Run(ctx context.Context, claimID int64, trigger string, attempt, maxAttempts int, leaseToken string) (RunResult, error) {
	if s.model == nil {
		return RunResult{Skipped: "disabled"}, nil
	}
	c, err := s.q.GetClaim(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunResult{}, ErrNotFound
	}
	if err != nil {
		return RunResult{}, err
	}
	if st := claims.Status(c.Status); st == claims.StatusClosed || st == claims.StatusDraft {
		return RunResult{Skipped: "claim_" + string(st)}, nil
	}
	if err := s.markInterrupted(ctx, claimID); err != nil {
		return RunResult{}, err
	}
	b, n, err := s.build(ctx, c)
	if n == 0 && err == nil {
		return RunResult{Skipped: "no_open_findings"}, nil
	}
	if errors.Is(err, ErrInputRejected) {
		// Pertahanan berlapis: payload tidak dikirim. Tidak diulang (hasil
		// pemeriksaan akan sama); dicatat tanpa isi.
		s.log.Warn("payload AI ditolak pemeriksaan kebocoran", "claim_id", claimID)
		return RunResult{Skipped: "input_rejected"}, audit.NewLogger(s.q).Record(ctx, audit.Entry{
			EntityType: audit.EntityClaim, EntityID: &claimID, Action: audit.ActionAIAnalysisFailed,
			After: map[string]any{"error_code": CodeInputRejected, "final": true, "model": s.model.Name(),
				"prompt_version": PromptVersion, "trigger": trigger},
		})
	}
	if err != nil {
		return RunResult{}, err
	}
	row, err := s.q.StartAIAnalysis(ctx, db.StartAIAnalysisParams{
		ClaimID: claimID, Model: s.model.Name(), PromptVersion: PromptVersion,
		InputHash: b.Hash, FindingCount: int32(n),
		LeaseToken: leaseToken, LeaseSeconds: int32(LeaseDuration / time.Second),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// Sudah completed, atau sedang dijalankan job lain (lease aktif).
		return RunResult{Skipped: "completed_or_in_progress"}, nil
	}
	if err != nil {
		return RunResult{}, err
	}
	res := RunResult{AnalysisID: row.ID}
	if err := s.audit(ctx, row, audit.ActionAIAnalysisStarted, map[string]any{
		"trigger": trigger, "attempt": attempt, "finding_count": n,
	}); err != nil {
		return res, err
	}

	start := time.Now()
	resp, err := s.model.Analyze(ctx, Request{System: SystemPrompt, UserJSON: b.JSON, Schema: OutputSchema})
	latency := time.Since(start).Milliseconds()
	var out Output
	if err == nil {
		out, err = ParseAndValidate(resp.Text, b)
		if err != nil {
			err = &Error{Code: CodeInvalidOutput, Err: err}
		}
	}
	if err != nil {
		var me *Error
		if !errors.As(err, &me) {
			me = &Error{Code: CodeInternal, Retryable: true, Err: err}
		}
		final := !me.Retryable || attempt >= maxAttempts
		bg := context.WithoutCancel(ctx)
		if final {
			if ferr := s.q.FailAIAnalysis(bg, db.FailAIAnalysisParams{
				ID: row.ID, ErrorCode: &me.Code, ServedModel: strPtr(resp.Model),
				InputTokens: int32(resp.InputTokens), OutputTokens: int32(resp.OutputTokens), LatencyMs: int32(latency),
			}); ferr != nil {
				return res, ferr
			}
		}
		if aerr := s.audit(bg, row, audit.ActionAIAnalysisFailed, map[string]any{
			"error_code": me.Code, "final": final, "attempt": attempt, "latency_ms": latency,
			"input_tokens": resp.InputTokens, "output_tokens": resp.OutputTokens,
		}); aerr != nil {
			return res, aerr
		}
		// Hanya kode error yang di-log; tidak ada prompt atau keluaran.
		s.log.Warn("analisis AI gagal", "claim_id", claimID, "analysis_id", row.ID, "error_code", me.Code, "final", final)
		if final {
			return res, nil // kegagalan final tercatat; job tidak diulang
		}
		return res, me
	}

	outJSON, err := json.Marshal(out)
	if err != nil {
		return res, err
	}
	tokJSON, err := json.Marshal(b.Tokens)
	if err != nil {
		return res, err
	}
	if err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := s.q.WithTx(tx)
		if err := q.CompleteAIAnalysis(ctx, db.CompleteAIAnalysisParams{
			ID: row.ID, Summary: &out.Summary, OutputJson: outJSON, TokenMap: tokJSON, ServedModel: strPtr(resp.Model),
			InputTokens: int32(resp.InputTokens), OutputTokens: int32(resp.OutputTokens), LatencyMs: int32(latency),
		}); err != nil {
			return err
		}
		return s.auditQ(ctx, q, row, audit.ActionAIAnalysisCompleted, map[string]any{
			"served_model": resp.Model, "finding_count": n, "latency_ms": latency,
			"input_tokens": resp.InputTokens, "output_tokens": resp.OutputTokens,
		})
	}); err != nil {
		return res, err
	}
	res.Completed = true
	s.log.Info("analisis AI selesai", "claim_id", claimID, "analysis_id", row.ID, "latency_ms", latency)
	return res, nil
}

// markInterrupted menandai baris 'running' dengan lease kedaluwarsa
// (worker mati/dibatalkan) sebagai gagal AI_INTERRUPTED.
func (s *Service) markInterrupted(ctx context.Context, claimID int64) error {
	rows, err := s.q.MarkInterruptedAIAnalyses(ctx, claimID)
	if err != nil {
		return err
	}
	for _, r := range rows {
		id := r.ID
		if err := audit.NewLogger(s.q).Record(ctx, audit.Entry{
			EntityType: audit.EntityAIAnalysis, EntityID: &id, Action: audit.ActionAIAnalysisFailed,
			After: map[string]any{"claim_id": r.ClaimID, "model": r.Model, "prompt_version": r.PromptVersion,
				"error_code": CodeInterrupted, "final": true},
		}); err != nil {
			return err
		}
	}
	return nil
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Service) audit(ctx context.Context, row db.AiAnalysis, action string, after map[string]any) error {
	return s.auditQ(ctx, s.q, row, action, after)
}

func (s *Service) auditQ(ctx context.Context, q *db.Queries, row db.AiAnalysis, action string, after map[string]any) error {
	after["claim_id"] = row.ClaimID
	after["model"] = row.Model
	after["prompt_version"] = row.PromptVersion
	return audit.NewLogger(q).Record(ctx, audit.Entry{
		EntityType: audit.EntityAIAnalysis, EntityID: &row.ID, Action: action, After: after,
	})
}

// --- Akses pengguna ---

func (s *Service) authorize(ctx context.Context, a claims.Actor, claimID int64, perm authz.Permission, op string) (db.Claim, error) {
	deny := func() error {
		if err := audit.NewLogger(s.q).Record(ctx, audit.Entry{
			UserID: &a.UserID, EntityType: audit.EntityClaim, EntityID: &claimID,
			Action: audit.ActionAccessDenied,
			After:  map[string]string{"layer": "service", "operation": op},
		}); err != nil {
			s.log.Error("gagal menulis audit access_denied", "error", err)
		}
		return authz.ErrForbidden
	}
	if !authz.Can(a.Role, perm) {
		return db.Claim{}, deny()
	}
	c, err := s.q.GetClaim(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Claim{}, ErrNotFound
	}
	if err != nil {
		return db.Claim{}, err
	}
	if !authz.CanAccessClaim(a.Role, a.UserID, c.AssignedTo) {
		return db.Claim{}, deny()
	}
	return c, nil
}

// RequestRun memasukkan job analisis atas permintaan petugas.
func (s *Service) RequestRun(ctx context.Context, a claims.Actor, claimID int64) error {
	c, err := s.authorize(ctx, a, claimID, authz.PermAIRun, "ai_analysis_run")
	if err != nil {
		return err
	}
	if s.model == nil || s.queue == nil {
		return ErrDisabled
	}
	if claims.Status(c.Status) == claims.StatusClosed {
		return ErrClaimClosed
	}
	n, err := s.q.CountUnreviewedFindings(ctx, claimID)
	if err != nil {
		return err
	}
	if n.Open+n.Escalated == 0 {
		return ErrNoFindings
	}
	if err := s.queue.EnqueueAIAnalysis(ctx, claimID, TriggerManual); err != nil {
		return err
	}
	return audit.NewLogger(s.q).Record(ctx, audit.Entry{
		UserID: &a.UserID, EntityType: audit.EntityClaim, EntityID: &claimID,
		Action: audit.ActionAIAnalysisRequested, After: map[string]any{"trigger": TriggerManual},
	})
}

// AfterValidation dipanggil setelah validasi selesai: bila ada temuan
// open dan fitur aktif, job analisis dimasukkan (input sama = tidak
// dianalisis ulang).
func (s *Service) AfterValidation(ctx context.Context, claimID int64, res validation.RunResult) error {
	if s.model == nil || s.queue == nil || res.Skipped != "" || res.Open == 0 {
		return nil
	}
	return s.queue.EnqueueAIAnalysis(ctx, claimID, TriggerValidation)
}

// --- Tampilan ---

// FindingNote adalah penjelasan AI untuk satu temuan (nilai sudah
// dikembalikan dari token ke nilai asli dari database).
type FindingNote struct {
	FindingID         int64
	Explanation       string
	RecommendedAction string
	EvidenceRefs      []int
	Uncertain         bool
}

// GroupNote adalah penjelasan AI untuk satu kelompok verifikasi manual
// (per dokumen).
type GroupNote struct {
	DocumentID        int64
	Explanation       string
	RecommendedAction string
}

// Panel adalah data panel "Ringkasan AI".
type Panel struct {
	// AnalysisID: analisis yang catatannya ditampilkan (0 bila tidak ada).
	AnalysisID int64
	Enabled    bool
	CanRun     bool
	Status     string // "", running, completed, failed
	ErrorCode  string
	// Stale: temuan open berubah (atau tidak ada lagi) sejak ringkasan
	// dibuat; ringkasan lama TIDAK ditampilkan sebagai hasil terkini.
	Stale bool
	// InputRejected: payload untuk temuan saat ini ditolak pemeriksaan
	// kebocoran; ringkasan tidak dapat dibuat.
	InputRejected bool
	Summary       string
	Notes         map[int64]FindingNote
	GroupNotes    map[int64]GroupNote
	Model         string
	ServedModel   string
	Prompt        string
	UpdatedAt     time.Time
	HasFindings   bool
	FindingCount  int
}

// ErrorLabel untuk UI (netral, tanpa detail teknis).
func (p Panel) ErrorLabel() string {
	switch p.ErrorCode {
	case CodeInvalidOutput:
		return "Keluaran AI tidak lolos pemeriksaan keamanan dan format, sehingga tidak ditampilkan."
	case CodeRefusal:
		return "Model AI tidak memproses permintaan ini."
	case CodeTimeout:
		return "Permintaan AI melebihi batas waktu."
	case CodeRateLimited:
		return "Batas permintaan penyedia AI tercapai; coba lagi nanti."
	case CodeTruncated:
		return "Keluaran AI terpotong sehingga tidak ditampilkan."
	case CodeInterrupted:
		return "Pembuatan ringkasan terhenti sebelum selesai."
	case "":
		return ""
	}
	return "Ringkasan AI gagal dibuat."
}

// GetPanel mengembalikan panel untuk pengguna yang berhak.
func (s *Service) GetPanel(ctx context.Context, a claims.Actor, claimID int64) (Panel, error) {
	c, err := s.authorize(ctx, a, claimID, authz.PermClaimsView, "ai_analysis_view")
	if err != nil {
		return Panel{}, err
	}
	p := Panel{Enabled: s.model != nil}
	p.CanRun = p.Enabled && s.queue != nil && authz.Can(a.Role, authz.PermAIRun) && claims.Status(c.Status) != claims.StatusClosed
	row, err := s.q.LatestAIAnalysis(ctx, claimID)
	if errors.Is(err, pgx.ErrNoRows) {
		row = db.AiAnalysis{}
	} else if err != nil {
		return Panel{}, err
	}
	if p.Enabled {
		// Kegagalan menyusun payload tidak boleh menjatuhkan halaman
		// detail klaim: panel saja yang menampilkan keterangan.
		b, n, err := s.build(ctx, c)
		p.FindingCount = n
		un, cerr := s.q.CountUnreviewedFindings(ctx, claimID)
		if cerr != nil {
			return Panel{}, cerr
		}
		p.HasFindings = un.Open+un.Escalated > 0
		switch {
		case errors.Is(err, ErrInputRejected):
			p.InputRejected = true
		case err != nil:
			s.log.Warn("panel AI: gagal menyusun input", "claim_id", claimID)
			p.InputRejected = true
		case row.ID != 0 && (n == 0 || b.Hash != row.InputHash):
			p.Stale = true
		}
		if p.InputRejected {
			p.CanRun = false
		}
	}
	if row.ID == 0 {
		return p, nil
	}
	p.Status, p.Model, p.Prompt, p.UpdatedAt = row.Status, row.Model, row.PromptVersion, row.UpdatedAt
	if row.ErrorCode != nil {
		p.ErrorCode = *row.ErrorCode
	}
	if row.ServedModel != nil {
		p.ServedModel = *row.ServedModel
	}
	if row.Status == "running" && (row.LeaseExpiresAt == nil || row.LeaseExpiresAt.Before(time.Now())) {
		// Worker mati/dibatalkan; akan ditandai gagal pada proses berikutnya.
		p.Status, p.ErrorCode = "failed", CodeInterrupted
	}
	if row.Status != "completed" || p.Stale {
		return p, nil
	}
	var out Output
	var tokens TokenMap
	if err := json.Unmarshal(row.OutputJson, &out); err != nil {
		return Panel{}, err
	}
	if err := json.Unmarshal(row.TokenMap, &tokens); err != nil {
		return Panel{}, err
	}
	p.AnalysisID = row.ID
	p.Summary = Render(out.Summary, tokens)
	p.Notes = map[int64]FindingNote{}
	for _, f := range out.Findings {
		p.Notes[f.FindingID] = FindingNote{
			FindingID: f.FindingID, Explanation: Render(f.Explanation, tokens),
			RecommendedAction: Render(f.RecommendedAction, tokens), EvidenceRefs: f.EvidenceRefs, Uncertain: f.Uncertain,
		}
	}
	p.GroupNotes = map[int64]GroupNote{}
	for _, d := range out.DocumentChecks {
		p.GroupNotes[d.DocumentID] = GroupNote{
			DocumentID: d.DocumentID, Explanation: Render(d.Explanation, tokens),
			RecommendedAction: Render(d.RecommendedAction, tokens),
		}
	}
	return p, nil
}
