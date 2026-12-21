package validation

import (
	"reflect"
	"testing"
)

// Seluruh data SINTETIS; nilai evidence tidak dipakai pengelompokan.

func nmv(doc int64, docType, field string, page int) ReviewRef {
	return ReviewRef{Code: CodeNeedsManualVerification, Fingerprint: CodeNeedsManualVerification + "|" + field,
		Evidence: []Evidence{{Source: SourceDocument, DocumentID: doc, DocumentType: docType, Page: page, Field: field}}}
}

func concreteRef(code string, doc int64) ReviewRef {
	ev := []Evidence{{Source: SourceClaimRecord, Field: "claimant_name"}}
	if doc > 0 {
		ev = append([]Evidence{{Source: SourceDocument, DocumentID: doc, DocumentType: "kuitansi", Page: 1, Field: "amount"}}, ev...)
	}
	return ReviewRef{Code: code, Fingerprint: code + "|x", Evidence: ev}
}

func TestGroupForReview(t *testing.T) {
	cmp := nmv(3, "identitas", "claimant_name", 1)
	cmp.Fingerprint = CodeNeedsManualVerification + "|cmp|claimant_name"
	refs := []ReviewRef{
		concreteRef(CodeNameMismatch, 0),            // 0: konkret tanpa dokumen
		nmv(5, "kuitansi", "amount", 1),             // 1
		nmv(5, "kuitansi", "invoice_date", 1),       // 2
		nmv(5, "kuitansi", "amount", 2),             // 3: field sama, halaman lain
		concreteRef(CodeDateInconsistency, 5),       // 4: konkret di dok 5
		cmp,                                         // 5: NMV perbandingan, dok 3
		concreteRef(CodePolicyMismatch, 3),          // 6
		concreteRef(CodePolicyMismatch, 3),          // 7
		nmv(9, "resume_medis", "admission_date", 1), // 8: dok 9, kualitas rendah
		concreteRef(CodeLowQualityDocument, 9),      // 9
		{Code: CodeNeedsManualVerification, Fingerprint: "NEEDS_MANUAL_VERIFICATION|orphan"}, // 10: tanpa dokumen
	}
	concrete, groups := GroupForReview(refs)
	if !reflect.DeepEqual(concrete, []int{0, 4, 6, 7, 9, 10}) {
		t.Fatalf("konkret %v", concrete)
	}
	if len(groups) != 3 || groups[0].DocumentID != 3 || groups[1].DocumentID != 5 || groups[2].DocumentID != 9 {
		t.Fatalf("kelompok harus urut document_id: %+v", groups)
	}
	g3, g5, g9 := groups[0], groups[1], groups[2]
	if g5.Count() != 3 || !reflect.DeepEqual(g5.Fields, []string{"amount", "invoice_date"}) || !reflect.DeepEqual(g5.Pages, []int{1, 2}) ||
		g5.OtherCount != 1 || !g5.SuggestReupload || g5.LowQuality {
		t.Fatalf("dok 5 (3 NMV vs 1 konkret) harus menyarankan unggah ulang: %+v", g5)
	}
	if g3.Count() != 1 || g3.Comparisons != 1 || g3.OtherCount != 2 || g3.SuggestReupload {
		t.Fatalf("dok 3 (1 NMV perbandingan, 2 konkret): %+v", g3)
	}
	if !g9.LowQuality || !g9.SuggestReupload {
		t.Fatalf("dok 9 kualitas rendah harus menyarankan unggah ulang: %+v", g9)
	}
	if g5.Headline() != "3 butir perlu dicek manual" || g5.FieldLabels() == "" {
		t.Fatalf("headline %q labels %q", g5.Headline(), g5.FieldLabels())
	}
	before, after := ReviewItems(refs)
	if before != 11 || after != 9 {
		t.Fatalf("butir tinjauan %d→%d", before, after)
	}
}

func TestGroupForReviewMajorityThreshold(t *testing.T) {
	cases := []struct {
		name  string
		nmv   int
		other int
		want  bool
	}{
		{"satu NMV saja", 1, 0, false},
		{"dua NMV tanpa temuan lain", 2, 0, true},
		{"seimbang bukan mayoritas", 2, 2, false},
		{"mayoritas", 3, 2, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var refs []ReviewRef
			for i := 0; i < tc.nmv; i++ {
				refs = append(refs, nmv(7, "kuitansi", "amount", i+1))
			}
			for i := 0; i < tc.other; i++ {
				refs = append(refs, concreteRef(CodeDateInconsistency, 7))
			}
			_, groups := GroupForReview(refs)
			if len(groups) != 1 || groups[0].SuggestReupload != tc.want {
				t.Fatalf("groups %+v, harap SuggestReupload=%v", groups, tc.want)
			}
		})
	}
}

func TestGroupForReviewNoNMV(t *testing.T) {
	refs := []ReviewRef{concreteRef(CodeNameMismatch, 1), concreteRef(CodeMissingDocument, 0)}
	concrete, groups := GroupForReview(refs)
	if len(concrete) != 2 || groups != nil {
		t.Fatalf("%v %+v", concrete, groups)
	}
	if b, a := ReviewItems(refs); b != 2 || a != 2 {
		t.Fatalf("%d→%d", b, a)
	}
}
