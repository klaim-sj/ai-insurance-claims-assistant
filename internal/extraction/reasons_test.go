package extraction

import (
	"testing"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/ocr"
)

// Data SINTETIS.

func ln(words ...string) ocr.Line { return line(words...) }

func extract1(docType string, k Key, lines ...ocr.Line) Field {
	return get(Extract(docType, lpage(lines...)), k)
}

// Tahap 5.6: alasan status field.
func TestFieldReasons(t *testing.T) {
	cases := []struct {
		name       string
		docType    string
		key        Key
		lines      []ocr.Line
		wantStatus Status
		wantReason Reason
	}{
		{"label tidak ada di dokumen", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nama", "Peserta", ":", "Nama", "Fiktif")}, StatusNotFound, ReasonLabelNotFound},
		{"label ada, nilai kosong sebaris (akhir dokumen)", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis", ":")}, StatusNotFound, ReasonLabelFoundValueEmpty},
		{"label ada, nilai kosong; baris berikut label lain", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis", ":"), ln("NIK", ":", "0000010101900001")}, StatusNotFound, ReasonLabelFoundValueEmpty},
		{"label ada, isinya hanya garis/tanda baca", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis", "|", "—", "|")}, StatusNotFound, ReasonLabelFoundValueEmpty},
		{"nilai sebaris valid → found tanpa alasan", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis", ":", "POL-UJI-0001")}, StatusFound, ""},
		{"format tidak valid", "kuitansi", KeyDocumentDate,
			[]ocr.Line{ln("Tanggal", ":", "kemarin")}, StatusUncertain, ReasonValueFormatInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := extract1(tc.docType, tc.key, tc.lines...)
			if f.Status != tc.wantStatus || f.Reason != tc.wantReason {
				t.Fatalf("dapat %s/%q, harap %s/%q (%+v)", f.Status, f.Reason, tc.wantStatus, tc.wantReason, f)
			}
			if f.Status == StatusNotFound && f.Value != "" {
				t.Fatal("not_found tidak boleh bernilai")
			}
			if f.Reason == ReasonLabelFoundValueEmpty && (f.Page != 1 || f.Excerpt == "") {
				t.Fatalf("label ditemukan harus menyertakan halaman & kutipan label: %+v", f)
			}
		})
	}
	// Halaman tidak terbaca.
	unreadable := []ocr.Page{{Number: 1, Engine: ocr.EngineTesseract, WordCount: 2, MeanConfidence: fp(20)}}
	if f := get(Extract("identitas", unreadable), KeyNIK); f.Status != StatusUncertain || f.Reason != ReasonPageUnreadable {
		t.Fatalf("halaman tidak terbaca: %+v", f)
	}
	for _, r := range Reasons() {
		if r.Label() == "" {
			t.Errorf("alasan %s tanpa label UI", r)
		}
	}
}

// Tahap 5.6: nilai yang diambil dari baris lain hanya found bila formatnya
// menguatkan pasangan label–nilai; nama tidak pernah dikuatkan formatnya.
func TestCrossLineValues(t *testing.T) {
	cases := []struct {
		name       string
		docType    string
		key        Key
		lines      []ocr.Line
		wantStatus Status
		wantValue  string
	}{
		{"polis terstruktur di baris berikut (label + ':')", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis", ":"), ln("POL-DEMO-0101")}, StatusFound, "POL-DEMO-0101"},
		{"polis terstruktur di bawah label tanpa pemisah", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis"), ln("POL-DEMO-0101")}, StatusFound, "POL-DEMO-0101"},
		{"polis tidak terstruktur di baris berikut → uncertain", "formulir_klaim", KeyPolicyNumber,
			[]ocr.Line{ln("Nomor", "Polis", ":"), ln("A12345")}, StatusUncertain, "A12345"},
		{"nama di baris berikut → selalu uncertain", "formulir_klaim", KeyClaimantName,
			[]ocr.Line{ln("Nama", "Peserta"), ln("Nama", "Fiktif", "Uji")}, StatusUncertain, "Nama Fiktif Uji"},
		{"nama sebaris → found", "formulir_klaim", KeyClaimantName,
			[]ocr.Line{ln("Nama", "Peserta", ":", "Nama", "Fiktif", "Uji")}, StatusFound, "Nama Fiktif Uji"},
		{"tanggal valid di baris berikut → found", "formulir_klaim", KeyEventDate,
			[]ocr.Line{ln("Tanggal", "Kejadian"), ln("14.08.2026")}, StatusFound, "2026-08-14"},
		{"nominal dengan Rp di baris berikut → found", "kuitansi", KeyAmount,
			[]ocr.Line{ln("Jumlah", "Dibayar", ":"), ln("Rp", "1.850.000")}, StatusFound, "1850000"},
		{"nominal polos tanpa Rp/pemisah di baris berikut → uncertain", "kuitansi", KeyAmount,
			[]ocr.Line{ln("Jumlah", "Dibayar", ":"), ln("1850000")}, StatusUncertain, "1850000"},
		{"NIK 16 digit di baris berikut → found (tersamar)", "identitas", KeyNIK,
			[]ocr.Line{ln("NIK", ":"), ln("0000010101900001")}, StatusFound, "0000********0001"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := extract1(tc.docType, tc.key, tc.lines...)
			if f.Status != tc.wantStatus || f.Value != tc.wantValue {
				t.Fatalf("dapat %s %q (%q), harap %s %q", f.Status, f.Value, f.Reason, tc.wantStatus, tc.wantValue)
			}
			if tc.wantStatus == StatusUncertain && f.Reason != ReasonValueFromOtherLine {
				t.Fatalf("alasan harus value_from_other_line, dapat %q", f.Reason)
			}
		})
	}
}
