package review

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/extraction"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/pii"
)

// MaxNoteLength: panjang maksimum catatan (karakter).
const MaxNoteLength = 280

// InputError adalah penolakan yang aman ditampilkan ke petugas (tanpa nilai
// input). Conflict: keadaan sudah berubah, bukan salah isi.
type InputError struct {
	Msg      string
	Conflict bool
}

func (e *InputError) Error() string { return e.Msg }

var (
	ErrStale           = &InputError{"Temuan sudah berubah sejak halaman dibuka. Periksa keadaan terbaru lalu putuskan kembali.", true}
	ErrClaimNotOpen    = &InputError{"Klaim tidak sedang dalam tahap peninjauan, sehingga keputusan temuan tidak dapat diubah.", true}
	ErrFindingResolved = &InputError{"Kondisi temuan ini sudah tidak terdeteksi, sehingga tidak perlu diputuskan.", true}
	ErrSupervisorOnly  = &InputError{"Temuan ini menunggu atau sudah diputuskan supervisor.", true}
	ErrDecision        = &InputError{"Pilih keputusan dan alasan yang tersedia.", false}
	ErrSelfEscalate    = &InputError{"Supervisor memutuskan temuan secara langsung, tidak lewat eskalasi.", false}
	ErrNoteTooLong     = &InputError{fmt.Sprintf("Catatan maksimal %d karakter.", MaxNoteLength), false}
	ErrNotePII         = &InputError{"Catatan tampak memuat data pribadi (NIK, telepon, atau email). Hapus data tersebut.", false}
	ErrAIChoice        = &InputError{"Pilih apakah Anda mengikuti saran AI atau memilih tindakan lain.", false}
	ErrAIAnalysis      = &InputError{"Saran AI yang dirujuk tidak berlaku untuk temuan ini. Muat ulang halaman.", true}
	ErrBulk            = &InputError{"Verifikasi sekaligus hanya untuk butir verifikasi manual yang masih terbuka pada satu dokumen.", false}
	ErrNotCorrectable  = &InputError{"Field ini bukan bagian dari bukti temuan, sehingga tidak dapat dikoreksi di sini.", false}
	ErrNoChange        = &InputError{"Nilai koreksi sama dengan nilai saat ini. Gunakan keputusan Terima bila nilainya sudah benar.", false}
)

var (
	emailRe = regexp.MustCompile(`[^\s@]+@[^\s@]+\.[^\s@]+`)
	phoneRe = regexp.MustCompile(`(\+?62|\b0)[\s.-]?8([\s.-]?[0-9]){7,}`)
)

// normalizeNote merapikan catatan. Pola data pribadi yang dapat dikenali
// ditolak; informasi medis tidak dapat dideteksi, sehingga UI memperingatkan.
func normalizeNote(s string) (*string, error) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	switch {
	case s == "":
		return nil, nil
	case !utf8.ValidString(s) || strings.ContainsRune(s, 0):
		return nil, ErrDecision
	case utf8.RuneCountInString(s) > MaxNoteLength:
		return nil, ErrNoteTooLong
	case pii.ContainsUnmaskedNIK(s) || emailRe.MatchString(s) || phoneRe.MatchString(s):
		return nil, ErrNotePII
	}
	return &s, nil
}

// CorrectionInput adalah koreksi satu field. NIK tidak pernah diterima utuh:
// hanya 4 digit pertama dan 4 digit terakhir.
type CorrectionInput struct {
	DocumentID       int64
	Field            string
	Value            string
	NIKFirst, NIKEnd string
}

var (
	// Koreksi mencatat apa yang tertulis di dokumen, jadi lebih longgar dari
	// validasi data klaim (gelar dengan koma, prefiks polis lain). Ruas polis
	// dibatasi agar tidak dapat memuat NIK.
	nameRe   = regexp.MustCompile(`^\p{L}[\p{L} .,'’-]{1,99}$`)
	policyRe = regexp.MustCompile(`^[A-Z]{2,6}(-[A-Z0-9]{2,6}){1,3}$`)
	spaceRe  = regexp.MustCompile(`\s+`)
	amountRe = regexp.MustCompile(`^([0-9]{1,3}(\.[0-9]{3})+|[0-9]+)$`)
	endRe    = regexp.MustCompile(`^[0-9]{4}$`)
)

// normalize mengembalikan nilai dalam bentuk yang sama dengan hasil
// ekstraksi (tanggal YYYY-MM-DD, nominal rupiah bulat, NIK tersamar).
func (c CorrectionInput) normalize() (string, error) {
	v := strings.TrimSpace(spaceRe.ReplaceAllString(c.Value, " "))
	bad := func(msg string) (string, error) { return "", &InputError{Msg: msg} }
	switch extraction.Key(c.Field) {
	case extraction.KeyClaimantName:
		if !nameRe.MatchString(v) {
			return bad("Nama koreksi harus 2–100 karakter berupa huruf, spasi, titik, koma, apostrof, atau tanda hubung.")
		}
	case extraction.KeyPolicyNumber:
		v = strings.ToUpper(v)
		if !policyRe.MatchString(v) {
			return bad("Nomor polis koreksi harus seperti yang tertulis di dokumen, misalnya POL-DEMO-0000.")
		}
	case extraction.KeyEventDate, extraction.KeyDocumentDate:
		d, err := time.Parse(claims.DateLayout, v)
		if err != nil || d.Year() < 2000 || d.Year() > 2100 {
			return bad("Tanggal koreksi tidak valid.")
		}
	case extraction.KeyAmount:
		v = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(v, "Rp"), "."))
		if !amountRe.MatchString(v) {
			return bad("Nominal koreksi harus berupa rupiah bulat, misalnya 2750000 atau 2.750.000.")
		}
		v = strings.TrimLeft(strings.ReplaceAll(v, ".", ""), "0")
		if v == "" || len(v) > 12 {
			return bad("Nominal koreksi di luar batas yang wajar.")
		}
	case extraction.KeyNIK:
		if v != "" || !endRe.MatchString(c.NIKFirst) || !endRe.MatchString(c.NIKEnd) {
			return bad("Isi hanya 4 digit pertama dan 4 digit terakhir NIK.")
		}
		if c.NIKFirst != "0000" {
			return bad("NIK simulasi harus berawalan 0000.")
		}
		v = c.NIKFirst + "********" + c.NIKEnd
	default:
		return "", ErrNotCorrectable
	}
	return v, nil
}
