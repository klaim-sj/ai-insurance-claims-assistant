package validation

import (
	"fmt"
	"sort"
	"strings"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/extraction"
)

// Pengelompokan NEEDS_MANUAL_VERIFICATION (Tahap 6.2).
//
// NMV bisa mendominasi temuan (±80% di holdout2). Agar petugas tidak
// menelusuri puluhan butir satu per satu, NMV dikelompokkan per dokumen
// ("Dokumen X: 5 field perlu dicek manual"); temuan konkret (mismatch,
// tanggal, dokumen hilang, kualitas rendah, field kosong) tetap berdiri
// sendiri. Bila sebagian besar temuan sebuah dokumen adalah NMV, sarannya
// adalah meminta unggah ulang dokumen yang lebih jelas atau memverifikasi
// dokumen itu secara manual, bukan memeriksa field satu per satu.

// ReviewRef adalah data minimal satu temuan open untuk pengelompokan.
type ReviewRef struct {
	Code        string
	Fingerprint string
	Evidence    []Evidence
}

// primaryDocument: dokumen pada evidence dokumen pertama (0 bila tidak ada).
func (r ReviewRef) primaryDocument() (int64, string) {
	for _, e := range r.Evidence {
		if e.Source == SourceDocument && e.DocumentID > 0 {
			return e.DocumentID, e.DocumentType
		}
	}
	return 0, ""
}

// IsComparison: NMV perbandingan (nama/polis berbeda tetapi tidak yakin).
func (r ReviewRef) IsComparison() bool {
	return strings.HasPrefix(r.Fingerprint, CodeNeedsManualVerification+"|cmp|")
}

// NMVGroup adalah kelompok NMV satu dokumen. Index merujuk ke urutan
// ReviewRef yang diberikan ke GroupForReview.
type NMVGroup struct {
	DocumentID   int64
	DocumentType string
	Index        []int
	Fields       []string // field unik (urut tampilan)
	Pages        []int
	Comparisons  int  // jumlah NMV perbandingan di kelompok ini
	OtherCount   int  // temuan konkret lain pada dokumen yang sama
	LowQuality   bool // dokumen juga punya LOW_QUALITY_DOCUMENT open
	// SuggestReupload: kualitas rendah, atau ≥ 2 NMV yang menjadi
	// mayoritas temuan dokumen ini.
	SuggestReupload bool
}

// Count: jumlah butir NMV di kelompok.
func (g NMVGroup) Count() int { return len(g.Index) }

// FieldLabels: label field untuk UI ("Nama, NIK (disamarkan)").
func (g NMVGroup) FieldLabels() string {
	labels := make([]string, 0, len(g.Fields))
	for _, f := range g.Fields {
		labels = append(labels, extraction.Key(f).Label())
	}
	return strings.Join(labels, ", ")
}

// Headline untuk UI dan input model.
func (g NMVGroup) Headline() string {
	return fmt.Sprintf("%d butir perlu dicek manual", g.Count())
}

// Suggestion: saran tindak lanjut kelompok (bukan keputusan klaim).
func (g NMVGroup) Suggestion() string {
	if g.SuggestReupload {
		return "Sebagian besar isi dokumen ini tidak dapat dibaca dengan yakin. Pertimbangkan meminta unggah ulang dokumen yang lebih jelas, atau verifikasi manual dokumen ini secara keseluruhan."
	}
	return "Cocokkan butir-butir ini langsung dengan pratinjau dokumen."
}

// GroupForReview memisahkan temuan open menjadi temuan konkret (indeks)
// dan kelompok NMV per dokumen. Urutan deterministik: kelompok menurut
// document_id; butir dalam kelompok menurut urutan masukan.
func GroupForReview(refs []ReviewRef) (concrete []int, groups []NMVGroup) {
	byDoc := map[int64]*NMVGroup{}
	other := map[int64]int{}
	lowQ := map[int64]bool{}
	var orphan []int // NMV tanpa evidence dokumen (seharusnya tidak terjadi)
	for i, r := range refs {
		doc, docType := r.primaryDocument()
		if r.Code != CodeNeedsManualVerification {
			concrete = append(concrete, i)
			if doc > 0 {
				other[doc]++
				if r.Code == CodeLowQualityDocument {
					lowQ[doc] = true
				}
			}
			continue
		}
		if doc == 0 {
			orphan = append(orphan, i)
			continue
		}
		g := byDoc[doc]
		if g == nil {
			g = &NMVGroup{DocumentID: doc, DocumentType: docType}
			byDoc[doc] = g
		}
		g.Index = append(g.Index, i)
		if r.IsComparison() {
			g.Comparisons++
		}
		for _, e := range r.Evidence {
			if e.Source != SourceDocument || e.DocumentID != doc {
				continue
			}
			if e.Field != "" && !contains(g.Fields, e.Field) {
				g.Fields = append(g.Fields, e.Field)
			}
			if e.Page > 0 && !containsInt(g.Pages, e.Page) {
				g.Pages = append(g.Pages, e.Page)
			}
		}
	}
	concrete = append(concrete, orphan...)
	sort.Ints(concrete)
	docs := make([]int64, 0, len(byDoc))
	for d := range byDoc {
		docs = append(docs, d)
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i] < docs[j] })
	for _, d := range docs {
		g := byDoc[d]
		sort.Ints(g.Pages)
		g.OtherCount = other[d]
		g.LowQuality = lowQ[d]
		n := g.Count()
		g.SuggestReupload = g.LowQuality || (n >= 2 && 2*n > n+g.OtherCount)
		groups = append(groups, *g)
	}
	return concrete, groups
}

// ReviewItems: jumlah butir yang harus ditinjau petugas sebelum dan
// sesudah pengelompokan NMV.
func ReviewItems(refs []ReviewRef) (before, after int) {
	concrete, groups := GroupForReview(refs)
	return len(refs), len(concrete) + len(groups)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func containsInt(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
