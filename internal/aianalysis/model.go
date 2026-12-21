package aianalysis

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// DefaultModel adalah model default (dapat diganti lewat AI_MODEL).
const DefaultModel = "claude-opus-5-5"

// Kode error analisis (disimpan di ai_analyses.error_code; tanpa isi).
const (
	CodeRefusal       = "AI_REFUSAL"
	CodeTimeout       = "AI_TIMEOUT"
	CodeProvider      = "AI_PROVIDER_ERROR"
	CodeRateLimited   = "AI_RATE_LIMITED"
	CodeTruncated     = "AI_OUTPUT_TRUNCATED"
	CodeInvalidOutput = "AI_OUTPUT_INVALID"
	CodeInternal      = "AI_INTERNAL_ERROR"
	CodeInterrupted   = "AI_INTERRUPTED"
	CodeInputRejected = "AI_INPUT_REJECTED"
)

// Request adalah satu permintaan ke model.
type Request struct {
	System    string
	UserJSON  []byte
	Schema    map[string]any
	MaxTokens int64
}

// Response adalah jawaban model (teks JSON + metrik).
type Response struct {
	Text         string
	Model        string // model yang benar-benar melayani (bisa model fallback)
	InputTokens  int64
	OutputTokens int64
}

// Error adalah kegagalan pemanggilan model dengan kode dan sifat retry.
type Error struct {
	Code      string
	Retryable bool
	Err       error
}

func (e *Error) Error() string {
	if e.Err == nil {
		return e.Code
	}
	return e.Code + ": " + e.Err.Error()
}
func (e *Error) Unwrap() error { return e.Err }

// Model memanggil LLM. Test memakai implementasi palsu; tidak ada panggilan
// API sungguhan di test maupun CI.
type Model interface {
	Name() string
	Analyze(ctx context.Context, req Request) (Response, error)
}

// AnthropicModel memanggil Claude lewat Messages API (structured outputs).
type AnthropicModel struct {
	client  anthropic.Client
	model   string
	timeout time.Duration
}

// NewAnthropicModel membuat model Claude. Kredensial dibaca SDK dari
// environment (ANTHROPIC_API_KEY); nilainya tidak pernah dicatat.
func NewAnthropicModel(model string, timeout time.Duration) *AnthropicModel {
	if model == "" {
		model = DefaultModel
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	// Retry hanya di tingkat job (River, maks. MaxAttempts) agar satu
	// kegagalan tidak berlipat menjadi panggilan model berulang.
	return &AnthropicModel{client: anthropic.NewClient(option.WithMaxRetries(0)), model: model, timeout: timeout}
}

// Name mengembalikan ID model yang diminta.
func (m *AnthropicModel) Name() string { return m.model }

// Analyze mengirim satu permintaan. Fallback sisi server ("default") aktif:
// bila model utama menolak karena klasifikasi keamanan, permintaan dilayani
// model fallback dalam panggilan yang sama.
func (m *AnthropicModel) Analyze(ctx context.Context, req Request) (Response, error) {
	ctx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 16000
	}
	msg, err := m.client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(m.model),
		MaxTokens: maxTokens,
		System:    []anthropic.BetaTextBlockParam{{Text: req.System}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(string(req.UserJSON))),
		},
		OutputConfig: anthropic.BetaOutputConfigParam{
			Effort: anthropic.BetaOutputConfigEffortMedium,
			Format: anthropic.BetaJSONOutputFormatParam{Schema: req.Schema},
		},
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	})
	if err != nil {
		return Response{}, classifyErr(ctx, err)
	}
	res := Response{Model: string(msg.Model), InputTokens: msg.Usage.InputTokens, OutputTokens: msg.Usage.OutputTokens}
	switch msg.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return res, &Error{Code: CodeRefusal}
	case anthropic.BetaStopReasonMaxTokens:
		return res, &Error{Code: CodeTruncated}
	}
	var b strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	res.Text = b.String()
	return res, nil
}

func classifyErr(ctx context.Context, err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Retryable: true, Err: errors.New("batas waktu permintaan AI")}
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.StatusCode == http.StatusTooManyRequests:
			return &Error{Code: CodeRateLimited, Retryable: true, Err: errors.New("rate limit penyedia AI")}
		case apiErr.StatusCode >= 500:
			return &Error{Code: CodeProvider, Retryable: true, Err: errors.New("gangguan penyedia AI")}
		default:
			// 4xx: konfigurasi/permintaan salah; mengulang tidak membantu.
			// Pesan penyedia tidak disalin (bisa memuat isi permintaan).
			return &Error{Code: CodeProvider, Err: errors.New("permintaan AI tidak diterima penyedia (status " + http.StatusText(apiErr.StatusCode) + ")")}
		}
	}
	return &Error{Code: CodeProvider, Retryable: true, Err: errors.New("koneksi ke penyedia AI gagal")}
}
