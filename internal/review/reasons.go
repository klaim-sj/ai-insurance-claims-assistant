// Package review mencatat keputusan petugas atas temuan (Tahap 7).
//
// Petugas yang memutuskan; aturan dan AI hanya memberi temuan dan saran.
// Keputusan menyangkut temuan, BUKAN manfaat atau kelayakan klaim. Riwayat
// keputusan append-only; status temuan mengikuti keputusan terakhir, kecuali
// validasi membuka kembali temuan karena nilai buktinya berubah.
package review

import "slices"

// Decision adalah keputusan petugas atas satu temuan.
type Decision string

const (
	// Accept: temuan benar / verifikasi manual selesai.
	Accept Decision = "accept"
	// Correct: hasil baca dibetulkan; validasi dijalankan ulang.
	Correct Decision = "correct"
	// Dismiss: temuan tidak perlu ditindaklanjuti.
	Dismiss Decision = "dismiss"
	// Escalate: minta pendapat supervisor.
	Escalate Decision = "escalate"
)

// Decisions dalam urutan tampilan.
var Decisions = []Decision{Accept, Correct, Dismiss, Escalate}

// Label untuk UI.
func (d Decision) Label() string {
	switch d {
	case Accept:
		return "Terima temuan"
	case Correct:
		return "Koreksi field"
	case Dismiss:
		return "Abaikan temuan"
	case Escalate:
		return "Eskalasi ke supervisor"
	}
	return string(d)
}

// Reason adalah satu kode alasan.
type Reason struct {
	Code  string
	Label string
	// For: keputusan yang boleh memakai alasan ini.
	For []Decision
}

// Kode alasan yang dirujuk kode program.
const (
	ReasonVerifiedManual = "verified_manual"
	ReasonOCRMisread     = "ocr_misread"
)

// Reasons adalah SATU-SATUNYA daftar kode alasan. Kode yang sudah pernah
// dipakai jangan dihapus atau diganti artinya (tersimpan di riwayat).
var Reasons = []Reason{
	{ReasonVerifiedManual, "Dokumen sesuai setelah dicek manual", []Decision{Accept, Dismiss}},
	{"finding_confirmed", "Temuan sesuai dengan isi dokumen", []Decision{Accept}},
	{"additional_document_requested", "Dokumen tambahan diminta", []Decision{Accept}},
	{ReasonOCRMisread, "OCR salah baca", []Decision{Correct, Dismiss}},
	{"name_variation", "Beda penulisan nama (singkatan/gelar)", []Decision{Accept, Dismiss}},
	{"supervisor_opinion_needed", "Perlu pendapat supervisor", []Decision{Escalate}},
	{"other", "Lainnya", []Decision{Accept, Correct, Dismiss, Escalate}},
}

// ReasonsFor mengembalikan alasan yang berlaku untuk keputusan d.
func ReasonsFor(d Decision) []Reason {
	var out []Reason
	for _, r := range Reasons {
		if slices.Contains(r.For, d) {
			out = append(out, r)
		}
	}
	return out
}

// ReasonLabel mengembalikan label kode alasan.
func ReasonLabel(code string) string {
	for _, r := range Reasons {
		if r.Code == code {
			return r.Label
		}
	}
	return code
}

func validReason(d Decision, code string) bool {
	return slices.ContainsFunc(ReasonsFor(d), func(r Reason) bool { return r.Code == code })
}
