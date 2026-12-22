package review

import (
	"context"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/authz"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/db"
)

// Metrics adalah metrik tinjauan agregat (tanpa data per orang atau klaim).
type Metrics struct {
	// Corrections: field yang dikoreksi / field terekstrak pada klaim yang
	// pernah ditandai sudah ditinjau.
	Corrections []db.MetricCorrectionsByFieldRow
	// Decisions: jumlah tiap keputusan per finding_code.
	Decisions []db.MetricDecisionsByCodeRow
	// AI: keputusan saat saran AI tampil, diikuti vs diganti, per alasan.
	AI []db.MetricAISuggestionsRow
}

// AITotals menjumlahkan saran AI yang diikuti dan diganti.
func (m Metrics) AITotals() (followed, replaced int64) {
	for _, r := range m.AI {
		followed += r.Followed
		replaced += r.Replaced
	}
	return
}

// Rate mengembalikan a/b, atau nil bila penyebut nol.
func Rate(a, b int64) *float64 {
	if b == 0 {
		return nil
	}
	v := float64(a) / float64(b)
	return &v
}

// Metrics menghitung metrik untuk peran yang boleh melihat laporan.
func (s *Service) Metrics(ctx context.Context, a claims.Actor) (Metrics, error) {
	var m Metrics
	if !authz.Can(a.Role, authz.PermReportsView) {
		return m, s.deny(ctx, a, nil, "review_metrics")
	}
	var err error
	if m.Corrections, err = s.q.MetricCorrectionsByField(ctx); err != nil {
		return m, err
	}
	if m.Decisions, err = s.q.MetricDecisionsByCode(ctx); err != nil {
		return m, err
	}
	m.AI, err = s.q.MetricAISuggestions(ctx)
	return m, err
}
