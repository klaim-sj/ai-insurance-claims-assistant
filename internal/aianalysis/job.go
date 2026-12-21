package aianalysis

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/riverqueue/river"
)

// AnalyzeClaimArgs adalah argumen job analisis AI. RequestedAt membedakan
// setiap permintaan; hasil tetap idempoten lewat input_hash.
type AnalyzeClaimArgs struct {
	ClaimID     int64  `json:"claim_id" river:"unique"`
	Trigger     string `json:"trigger"`
	RequestedAt string `json:"requested_at" river:"unique"`
}

// Kind adalah nama jenis job di River.
func (AnalyzeClaimArgs) Kind() string { return "analyze_claim" }

// MaxAttempts: retry terbatas untuk timeout/rate limit/gangguan penyedia.
const MaxAttempts = 3

// InsertOpts: unik per (klaim, permintaan).
func (AnalyzeClaimArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: MaxAttempts, UniqueOpts: river.UniqueOpts{ByArgs: true}}
}

// DebounceWindow: analisis otomatis setelah validasi ditunda dan
// digabung per klaim dalam jendela ini, agar unggahan bertahap (beberapa
// validasi beruntun) tidak memicu analisis untuk setiap keadaan sementara.
const DebounceWindow = 2 * time.Minute

// DebouncedInsert mengembalikan argumen dan opsi insert untuk pemicu
// otomatis: satu job per klaim per jendela, dijadwalkan di akhir jendela
// sehingga membaca temuan terakhir.
func DebouncedInsert(claimID int64, now time.Time) (AnalyzeClaimArgs, *river.InsertOpts) {
	end := now.UTC().Truncate(DebounceWindow).Add(DebounceWindow)
	return AnalyzeClaimArgs{ClaimID: claimID, Trigger: TriggerValidation}, &river.InsertOpts{
		ScheduledAt: end,
		UniqueOpts:  river.UniqueOpts{ByArgs: true, ByPeriod: DebounceWindow},
	}
}

// NewArgs membuat argumen untuk permintaan saat ini.
func NewArgs(claimID int64, trigger string) AnalyzeClaimArgs {
	return AnalyzeClaimArgs{ClaimID: claimID, Trigger: trigger, RequestedAt: time.Now().UTC().Format(time.RFC3339Nano)}
}

// Worker memproses job AnalyzeClaim.
type Worker struct {
	river.WorkerDefaults[AnalyzeClaimArgs]
	svc *Service
	// RetryBase: jeda sebelum percobaan kedua (lalu ×4).
	RetryBase time.Duration
}

// NewWorker membuat Worker.
func NewWorker(svc *Service) *Worker { return &Worker{svc: svc, RetryBase: 30 * time.Second} }

// Timeout: satu percobaan (permintaan model punya batas waktunya sendiri).
func (w *Worker) Timeout(*river.Job[AnalyzeClaimArgs]) time.Duration { return 5 * time.Minute }

// NextRetry: backoff eksponensial terbatas.
func (w *Worker) NextRetry(job *river.Job[AnalyzeClaimArgs]) time.Time {
	d := w.RetryBase
	for i := 1; i < job.Attempt; i++ {
		d *= 4
	}
	return time.Now().Add(d)
}

// Work menjalankan satu percobaan analisis.
func (w *Worker) Work(ctx context.Context, job *river.Job[AnalyzeClaimArgs]) error {
	_, err := w.svc.Run(ctx, job.Args.ClaimID, job.Args.Trigger, job.Attempt, job.MaxAttempts, fmt.Sprintf("job:%d", job.ID))
	if errors.Is(err, ErrNotFound) {
		return river.JobCancel(err)
	}
	return err
}
