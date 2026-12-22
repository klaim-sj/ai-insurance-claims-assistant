package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/claims"
	"github.com/klaim-sj/ai-insurance-claims-assistant/internal/review"
)

// Tahap 7: keputusan petugas atas temuan. Route per klaim dijaga
// requirePerm + requireClaimAccess; service memeriksa ulang otorisasi.

func aiChoice(r *http.Request) review.AIChoice {
	var c review.AIChoice
	c.AnalysisID, _ = strconv.ParseInt(r.PostFormValue("ai_analysis_id"), 10, 64)
	if v := r.PostFormValue("ai_followed"); v == "yes" || v == "no" {
		yes := v == "yes"
		c.Followed = &yes
	}
	return c
}

// reviewError menampilkan penolakan dari service. true bila sudah ditangani.
func (s *Server) reviewError(w http.ResponseWriter, r *http.Request, err error) bool {
	var ie *review.InputError
	var ri *claims.ReviewIncompleteError
	var te *claims.TransitionError
	switch {
	case err == nil:
		return false
	case errors.As(err, &ie):
		code := http.StatusUnprocessableEntity
		if ie.Conflict {
			code = http.StatusConflict
		}
		s.renderDetail(w, r, code, ie.Msg, "", "")
	case errors.As(err, &ri):
		s.renderDetail(w, r, http.StatusConflict, "Klaim belum dapat ditandai sudah ditinjau: "+ri.Error()+".", "", "")
	case errors.As(err, &te):
		s.renderDetail(w, r, http.StatusConflict, "Klaim tidak dapat ditandai sudah ditinjau: "+te.Error()+".", "", "")
	case errors.Is(err, review.ErrNotFound):
		s.notFound(w, r)
	default:
		s.claimServiceError(w, r, err)
	}
	return true
}

func (s *Server) findingReview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	claimID := claimIDFrom(ctx)
	findingID, err := strconv.ParseInt(chi.URLParam(r, "findingID"), 10, 64)
	if err != nil {
		s.notFound(w, r)
		return
	}
	// choice = "<keputusan>:<kode alasan>", sehingga alasan selalu
	// berpasangan dengan keputusannya.
	decision, reason, _ := strings.Cut(r.PostFormValue("choice"), ":")
	req := review.Request{
		FindingID: findingID, Version: r.PostFormValue("version"), Decision: review.Decision(decision),
		ReasonCode: reason, Note: r.PostFormValue("note"), AI: aiChoice(r),
	}
	if req.Decision == review.Correct {
		docID, _ := strconv.ParseInt(r.PostFormValue("document_id"), 10, 64)
		req.Correction = &review.CorrectionInput{
			DocumentID: docID, Field: r.PostFormValue("field"), Value: r.PostFormValue("value"),
			NIKFirst: r.PostFormValue("nik_first"), NIKEnd: r.PostFormValue("nik_end"),
		}
	}
	run, err := s.review.Decide(ctx, actorOf(userFrom(ctx)), claimID, req)
	if s.reviewError(w, r, err) {
		return
	}
	msg := "Keputusan tersimpan."
	switch {
	case req.Decision == review.Escalate:
		msg = "Temuan dikirim ke antrean supervisor."
	case req.Decision == review.Correct && run.Skipped != "":
		msg = "Koreksi tersimpan. Validasi ulang berjalan otomatis setelah semua dokumen selesai diproses."
	case req.Decision == review.Correct:
		msg = fmt.Sprintf("Koreksi tersimpan dan validasi dijalankan ulang: %d temuan selesai, %d temuan baru atau dibuka kembali.",
			run.Resolved, run.Created+run.Reopened)
	}
	s.sm.Put(ctx, sessFlash, msg)
	http.Redirect(w, r, fmt.Sprintf("/claims/%d#findings", claimID), http.StatusSeeOther)
}

func (s *Server) findingsBulkVerify(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	claimID := claimIDFrom(ctx)
	req := review.BulkRequest{Note: r.PostFormValue("note"), AI: aiChoice(r)}
	req.DocumentID, _ = strconv.ParseInt(r.PostFormValue("document_id"), 10, 64)
	for _, it := range r.PostForm["item"] {
		id, version, _ := strings.Cut(it, ":")
		n, _ := strconv.ParseInt(id, 10, 64)
		req.Items = append(req.Items, review.BulkItem{FindingID: n, Version: version})
	}
	if r.PostFormValue("confirm") != "1" {
		s.renderDetail(w, r, http.StatusUnprocessableEntity, "Konfirmasi dulu bahwa semua field dokumen sudah dicek.", "", "")
		return
	}
	n, err := s.review.BulkVerify(ctx, actorOf(userFrom(ctx)), claimID, req)
	if s.reviewError(w, r, err) {
		return
	}
	s.sm.Put(ctx, sessFlash, fmt.Sprintf("%d butir verifikasi manual dokumen #%d diselesaikan.", n, req.DocumentID))
	http.Redirect(w, r, fmt.Sprintf("/claims/%d#findings", claimID), http.StatusSeeOther)
}

func (s *Server) reviewComplete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	claimID := claimIDFrom(ctx)
	c, err := s.review.Complete(ctx, actorOf(userFrom(ctx)), claimID)
	if s.reviewError(w, r, err) {
		return
	}
	s.sm.Put(ctx, sessFlash, fmt.Sprintf("Klaim %s ditandai sudah ditinjau. Status ini bukan keputusan manfaat klaim.", c.ClaimNumber))
	http.Redirect(w, r, fmt.Sprintf("/claims/%d", claimID), http.StatusSeeOther)
}

func (s *Server) escalations(w http.ResponseWriter, r *http.Request) {
	rows, err := s.review.Escalations(r.Context(), actorOf(userFrom(r.Context())))
	if err != nil {
		s.claimServiceError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "escalations", pageData{Title: "Perlu pendapat supervisor", Active: "/escalations", Data: rows})
}
