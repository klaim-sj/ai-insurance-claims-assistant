package review

import (
	"errors"
	"strings"
	"testing"
)

func TestReasonsConfig(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Reasons {
		if seen[r.Code] || r.Label == "" || len(r.For) == 0 {
			t.Errorf("alasan tidak valid: %+v", r)
		}
		seen[r.Code] = true
	}
	for _, d := range Decisions {
		if len(ReasonsFor(d)) == 0 {
			t.Errorf("keputusan %s tanpa alasan", d)
		}
	}
	if validReason(Accept, "supervisor_opinion_needed") || validReason("approve", "other") {
		t.Error("pasangan keputusan/alasan tidak sah diterima")
	}
}

func TestNormalizeNote(t *testing.T) {
	for in, want := range map[string]error{
		"": nil,
		"Sudah dicocokkan, dok. CLM-DEMO-0001 hal. 2": nil,
		strings.Repeat("é", 280):                      nil,
		strings.Repeat("a", 281):                      ErrNoteTooLong,
		"NIK 0000010101900001":                        ErrNotePII,
		"NIK 0000 0101 0190 0001":                     ErrNotePII,
		"hubungi 0800-0000-1234":                      ErrNotePII,
		"hubungi +62 800 0000 1234":                   ErrNotePII,
		"kirim ke uji.fiktif@example.com":             ErrNotePII,
	} {
		if _, err := normalizeNote(in); !errors.Is(err, want) {
			t.Errorf("%.30q: %v, harap %v", in, err, want)
		}
	}
}

func TestNormalizeCorrection(t *testing.T) {
	cases := []struct {
		in   CorrectionInput
		want string // kosong = ditolak
	}{
		{CorrectionInput{Field: "claimant_name", Value: "  Rani   Kusuma "}, "Rani Kusuma"},
		{CorrectionInput{Field: "claimant_name", Value: "Rani 123"}, ""},
		{CorrectionInput{Field: "claimant_name", Value: "Hj. Rani Kusuma, S.E."}, "Hj. Rani Kusuma, S.E."},
		{CorrectionInput{Field: "policy_number", Value: "POL-UJI-3315"}, "POL-UJI-3315"},
		{CorrectionInput{Field: "policy_number", Value: "KTP-0000010101900001"}, ""},
		{CorrectionInput{Field: "policy_number", Value: "pol-demo-0101"}, "POL-DEMO-0101"},
		{CorrectionInput{Field: "policy_number", Value: "ABC"}, ""},
		{CorrectionInput{Field: "event_date", Value: "2026-10-10"}, "2026-10-10"},
		{CorrectionInput{Field: "event_date", Value: "2026-02-30"}, ""},
		{CorrectionInput{Field: "amount", Value: "Rp 2.750.000"}, "2750000"},
		{CorrectionInput{Field: "amount", Value: "2.5"}, ""},
		{CorrectionInput{Field: "amount", Value: "2.750.000,00"}, ""},
		{CorrectionInput{Field: "nik", NIKFirst: "0000", NIKEnd: "0001"}, "0000********0001"},
		{CorrectionInput{Field: "nik", Value: "0000010101900001"}, ""},
		{CorrectionInput{Field: "nik", Value: "0000010101900001", NIKFirst: "0000", NIKEnd: "0001"}, ""},
		{CorrectionInput{Field: "nik", NIKFirst: "1234", NIKEnd: "0001"}, ""},
		{CorrectionInput{Field: "diagnosis", Value: "x"}, ""},
	}
	for _, c := range cases {
		got, err := c.in.normalize()
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%+v → %q, %v; harap %q", c.in, got, err, c.want)
		}
	}
}
