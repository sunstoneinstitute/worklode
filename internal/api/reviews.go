package api

import (
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/typesafe"
)

// The review routes of WL-REQ-1323: open and read a review, open, reply to and
// resolve threads, bare notes, and the two thread lists. Each write records one request event (review.*) as the parent
// of the WL-REQ-1780 events the store records as children in the same
// transaction, so no domain event is emitted twice.

// pathInt64 reads a positive integer path value, writing 400 when it is not.
func pathInt64(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, name+" must be a positive integer")
		return 0, false
	}
	return id, true
}

// recordReviewEvent is recordDocEvent for a review write: about names the
// review, thread or document, merged with the actor and the request into the
// payload. It writes the error response itself.
func (s *server) recordReviewEvent(w http.ResponseWriter, r *http.Request, eventType string,
	about map[string]any, req any, apply func(tx *sql.Tx, eventID int64) error) error {
	payload := map[string]any{"actor": actorIDFrom(r), "request": req}
	maps.Copy(payload, about)
	if err := s.recordEvent(r.Context(), docSource, eventType, payload, apply); err != nil {
		s.mapStoreErr(w, err)
		return err
	}
	return nil
}

// allowTaskSubject is the task half of a review route's permission: the route
// guard decided the doc permission, and a review of a change also needs perm.
// change is false for a document or rule review. It writes the 403.
func allowTaskSubject(w http.ResponseWriter, r *http.Request, change bool, perm Permission) bool {
	if !change {
		return true
	}
	if d := Decide(Request{Subject: subjectFrom(r), Permission: perm}); !d.Allowed {
		writeErr(w, http.StatusForbidden, denialMessage(d))
		return false
	}
	return true
}

// allowReview is allowTaskSubject for a route that names the review by id.
func (s *server) allowReview(w http.ResponseWriter, r *http.Request, id int64, perm Permission) bool {
	change, err := s.st.IsChangeReview(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return false
	}
	return allowTaskSubject(w, r, change, perm)
}

// refreshOpenThreads sets worklode_review_open_threads from a count after a
// thread write. A failed count leaves the gauge as it was.
func (s *server) refreshOpenThreads(r *http.Request) {
	counts, err := s.st.OpenThreadCounts(r.Context())
	if err != nil {
		s.log.Warn("count open review threads", "err", err)
		return
	}
	s.reviewMetrics.SetOpenThreads(counts)
}

// openReview handles POST /api/v1/reviews.
func (s *server) openReview(w http.ResponseWriter, r *http.Request) {
	var req model.OpenReviewInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if !allowTaskSubject(w, r, req.Task != "", permTaskWrite) {
		return
	}
	actorID, now := actorIDFrom(r), s.st.Now()
	var rev *model.Review
	if err := s.recordReviewEvent(w, r, "review.opened", map[string]any{"doc": req.Doc}, req,
		func(tx *sql.Tx, eventID int64) (err error) {
			rev, err = store.OpenReview(tx, now, req, actorID, eventID)
			return err
		}); err != nil {
		return
	}
	writeJSON(w, http.StatusCreated, rev)
}

// listReviews handles GET /api/v1/reviews. waiting is about the caller, so the
// answer depends on who asks.
func (s *server) listReviews(w http.ResponseWriter, r *http.Request) {
	var p model.ReviewListParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	var list []model.Review
	var err error
	if p.Waiting {
		var person bool
		if person, err = s.decidesAsPerson(r); err == nil {
			list, err = s.st.WaitingReviews(r.Context(), p, actorIDFrom(r), person)
		}
	} else {
		list, err = s.st.ListReviews(r.Context(), p)
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(list))
}

// getReview handles GET /api/v1/reviews/{id}: the review with its threads,
// their messages, and its rounds. `lode review show --json` prints it.
func (s *server) getReview(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	rev, err := s.st.GetReview(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if !allowTaskSubject(w, r, rev.IsChange(), permTaskRead) {
		return
	}
	writeJSON(w, http.StatusOK, rev)
}

// openReviewThread handles POST /api/v1/reviews/{id}/threads.
func (s *server) openReviewThread(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok || !s.allowReview(w, r, id, permTaskWrite) {
		return
	}
	s.openThread(w, r, map[string]any{"review": id}, func(tx *sql.Tx, now time.Time, in model.OpenThreadInput, actorID string, eventID int64) (*model.ReviewThread, error) {
		return store.OpenThread(tx, now, id, in, actorID, in.RaisedByTask, in.RaisedBySession, eventID)
	})
}

// openDocThread handles POST /api/v1/docs/{id}/threads: a bare note on the
// document or on a rule it arranges, with a section anchor or a range
// (WL-REQ-1319, WL-REQ-1323). A range on a spec is of its rendered body.
func (s *server) openDocThread(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	s.openThread(w, r, map[string]any{"doc": id}, func(tx *sql.Tx, now time.Time, in model.OpenThreadInput, actorID string, eventID int64) (*model.ReviewThread, error) {
		return store.OpenDocThread(tx, now, id, in, actorID, eventID)
	})
}

// openThread is the shared body of the two thread-opening routes.
func (s *server) openThread(w http.ResponseWriter, r *http.Request, about map[string]any,
	open func(tx *sql.Tx, now time.Time, in model.OpenThreadInput, actorID string, eventID int64) (*model.ReviewThread, error)) {
	var req model.OpenThreadInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID, now := actorIDFrom(r), s.st.Now()
	var th *model.ReviewThread
	if err := s.recordReviewEvent(w, r, "review.thread_opened", about, req,
		func(tx *sql.Tx, eventID int64) (err error) {
			th, err = open(tx, now, req, actorID, eventID)
			return err
		}); err != nil {
		return
	}
	s.reviewMetrics.Thread(th.Intent)
	s.refreshOpenThreads(r)
	writeJSON(w, http.StatusCreated, th)
}

// threadPath reads {tid}, and on the review-scoped spelling checks that the
// thread belongs to review {id}: a thread of another review, or a bare note,
// is 404 there. A thread of a change review needs the task write permission.
func (s *server) threadPath(w http.ResponseWriter, r *http.Request) (int64, bool) {
	tid, ok := pathInt64(w, r, "tid")
	if !ok {
		return 0, false
	}
	scoped := r.PathValue("id") != ""
	var id int64
	if scoped {
		if id, ok = pathInt64(w, r, "id"); !ok {
			return 0, false
		}
	}
	th, err := s.st.GetThread(r.Context(), tid)
	if err != nil {
		s.mapStoreErr(w, err)
		return 0, false
	}
	if scoped && th.Review != id {
		writeErr(w, http.StatusNotFound, "not found")
		return 0, false
	}
	if th.Review != 0 && !s.allowReview(w, r, th.Review, permTaskWrite) {
		return 0, false
	}
	return tid, true
}

// replyThread handles POST /api/v1/reviews/{id}/threads/{tid}/messages and
// POST /api/v1/threads/{tid}/messages.
func (s *server) replyThread(w http.ResponseWriter, r *http.Request) {
	tid, ok := s.threadPath(w, r)
	if !ok {
		return
	}
	var req model.ThreadReplyInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID, now := actorIDFrom(r), s.st.Now()
	var (
		m        model.ReviewMessage
		answered bool
		askedAt  time.Time
	)
	if err := s.recordReviewEvent(w, r, "review.message_added", map[string]any{"thread": tid}, req,
		func(tx *sql.Tx, eventID int64) (err error) {
			m, answered, askedAt, err = store.ReplyThread(tx, now, tid, req.Body, actorID, eventID)
			return err
		}); err != nil {
		return
	}
	if answered {
		s.reviewMetrics.QuestionAnswered(m.CreatedAt.Sub(askedAt))
	}
	writeJSON(w, http.StatusCreated, m)
}

// resolveThread handles POST /api/v1/reviews/{id}/threads/{tid}/resolve and
// POST /api/v1/threads/{tid}/resolve. The status defaults to resolved.
func (s *server) resolveThread(w http.ResponseWriter, r *http.Request) {
	tid, ok := s.threadPath(w, r)
	if !ok {
		return
	}
	var req model.ThreadResolveInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Status == "" {
		req.Status = "resolved"
	}
	person, err := s.decidesAsPerson(r)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	by, now := store.Reviewer{Actor: actorIDFrom(r), Person: person}, s.st.Now()
	var th *model.ReviewThread
	if err := s.recordReviewEvent(w, r, "review.thread_resolved", map[string]any{"thread": tid}, req,
		func(tx *sql.Tx, eventID int64) (err error) {
			if err := store.CheckThreadResolver(tx, tid, by); err != nil {
				return err
			}
			th, err = store.ResolveThread(tx, now, tid, by.Actor, req.Status, eventID)
			return err
		}); err != nil {
		return
	}
	s.kickReviewGate()
	s.refreshOpenThreads(r)
	writeJSON(w, http.StatusOK, th)
}

// docThreads handles GET /api/v1/docs/{id}/threads: bare notes and review
// threads on the document and the rules it arranges, obsolete included.
func (s *server) docThreads(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	var p model.DocThreadsParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	threads, err := s.st.ThreadsForSubject(r.Context(), id, 0, p.Version, p.Anchor, p.Status)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(threads))
}

// ruleThreads handles GET /api/v1/rules/{id}/threads, {id} a rule ref.
func (s *server) ruleThreads(w http.ResponseWriter, r *http.Request) {
	ref, ok := ruleRef(w, r)
	if !ok {
		return
	}
	var p model.RuleThreadsParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	rule, err := s.st.GetRule(r.Context(), ref.Key, ref.Number)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	threads, err := s.st.ThreadsForSubject(r.Context(), 0, rule.ID, p.Version, "", p.Status)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, nonNilSlice(threads))
}

// submitRound handles POST /api/v1/reviews/{id}/rounds. A body with a
// verdict is a reviewer round; one with base_ref and no verdict is an author
// round (WL-REQ-1323). client defaults to cli; the store refuses a value
// outside the WL-REQ-1322 CHECK with 422. A verdict on pull request heads that
// moved since is a 409, and nothing of the round is kept (WL-REQ-1777). A verdict
// that is the last approval of a submitted draft also accepts the document, as
// it does on the decide route, and the review comes back closed (WL-REQ-1659).
func (s *server) submitRound(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok || !s.allowReview(w, r, id, permTaskWrite) {
		return
	}
	var req model.ReviewRoundInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if (req.Verdict == "") == (req.BaseRef == "") {
		writeErr(w, http.StatusUnprocessableEntity,
			"a round sets verdict (a reviewer round) or base_ref (an author round), not both or neither")
		return
	}
	if req.Client == "" {
		req.Client = "cli"
	}
	if req.Verdict != "" && req.Client == "crit" {
		// Before the store write, never inside it (WL-REQ-1885).
		s.classifyIntents(r, id, req.Threads)
	}
	by := store.Reviewer{Actor: actorIDFrom(r), TaskToken: subjectFrom(r).TaskID != ""}
	if req.Verdict != "" {
		person, err := s.decidesAsPerson(r)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		by.Person = person && req.Client != "agent"
		if !s.judgeFiles(w, r, id, req, &by) {
			return
		}
	}
	now := s.st.Now()
	var rev *model.Review
	var accept approvalAcceptance
	if err := s.recordReviewEvent(w, r, "review.round_submitted", map[string]any{"review": id}, req,
		func(tx *sql.Tx, eventID int64) (err error) {
			if req.Verdict == "" {
				rev, err = store.SubmitAuthorRound(tx, now, id, req, by.Actor, eventID)
			} else {
				rev, err = store.SubmitReviewerRound(tx, now, id, req, by, eventID)
			}
			// A task-scoped token may not decide an approval or accept a document
			// on their own routes, so its verdict does not accept one here.
			if err != nil || rev.Doc == 0 || req.Verdict != "approved" || by.TaskToken {
				return err
			}
			lane, err := store.ApprovalByKey(tx, "doc", store.DocEntityID(rev.Doc), rev.BaseRef, by.Actor)
			if err != nil {
				return err
			}
			// A round names a version and no hash, so it covers no newer drafts.
			accept, err = s.acceptOnLastApproval(r.Context(), tx, lane, "", eventID)
			return err
		}); err != nil {
		if req.Verdict != "" {
			reason := "other"
			switch {
			case errors.Is(err, store.ErrHeadsMoved):
				reason = "heads"
			case errors.Is(err, store.ErrForbidden):
				reason = "reviewer"
			}
			s.reviewMetrics.RoundRefused(reason)
		}
		return
	}
	s.countAcceptance(accept)
	if accept.out != nil && accept.out.Accepted {
		closed, err := s.st.GetReview(r.Context(), id)
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		rev = closed
	}
	if rev.IsChange() {
		s.kickReviewGate()
	}
	s.reviewMetrics.Round(rev.Subject, req.Client)
	if req.Verdict != "" {
		// Rounds are ordered by round, so the last is the one just written.
		submitted := rev.Rounds[len(rev.Rounds)-1].SubmittedAt
		s.reviewMetrics.Verdict(req.Verdict, subjectFrom(r).Kind, submitted.Sub(rev.OpenedAt))
		for _, th := range req.Threads {
			s.reviewMetrics.Thread(th.Intent)
		}
		if len(req.Threads) > 0 || len(req.Resolve) > 0 {
			s.refreshOpenThreads(r)
		}
	}
	writeJSON(w, http.StatusCreated, rev)
}

// classifyIntents sets the intent of every crit thread that has none with one
// Jev request for the round, falling back to change_request with classifier
// default when TypeSafe is unconfigured or fails (WL-REQ-1885). It never
// refuses the round.
func (s *server) classifyIntents(r *http.Request, reviewID int64, threads []model.OpenThreadInput) {
	subject := review.IntentSubject{}
	if rev, err := s.st.GetReview(r.Context(), reviewID); err == nil {
		subject.Kind = rev.Subject
		switch {
		case rev.Doc != 0:
			if d, err := s.st.GetDoc(r.Context(), rev.Doc); err == nil {
				subject.Title = string(d.Title)
			}
		case rev.Task != "":
			if t, err := s.st.GetTask(r.Context(), rev.Task); err == nil {
				subject.Title = string(t.Title)
			}
		case len(rev.Pulls) == 1:
			subject.Title = rev.Pulls[0].Title
		}
	}
	state, questions := review.IntentQuestions(subject, threads)
	if len(questions) == 0 {
		return
	}
	answers, err := s.typesafe.Ask(r.Context(), s.typesafeModel, state, questions)
	fallback := "default_error"
	if errors.Is(err, typesafe.ErrUnconfigured) {
		fallback = "default_unconfigured"
	}
	review.ApplyIntents(threads, answers)
	for _, th := range threads {
		switch th.IntentClassifier {
		case "jev":
			s.reviewMetrics.IntentClassified("jev", th.Intent)
		case "default":
			s.reviewMetrics.IntentClassified(fallback, th.Intent)
		}
	}
}

// getRound handles GET /api/v1/reviews/{id}/rounds/{n}: one reviewer round.
// An author round is not a row (WL-REQ-1322), so its number is 404.
func (s *server) getRound(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	n, ok := pathInt64(w, r, "n")
	if !ok {
		return
	}
	rev, err := s.st.GetReview(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if !allowTaskSubject(w, r, rev.IsChange(), permTaskRead) {
		return
	}
	for _, rd := range rev.Rounds {
		if int64(rd.Round) == n {
			writeJSON(w, http.StatusOK, rd)
			return
		}
	}
	writeErr(w, http.StatusNotFound, "not found")
}

// maxEventsTimeout caps the events feed's timeout parameter.
const maxEventsTimeout = 60 * time.Second

// reviewEvents handles GET /api/v1/reviews/{id}/events?after=&timeout=. It
// answers at once when a message has a seq above after, or a thread was
// resolved since the poll started. Otherwise it re-reads every second until
// the timeout, then answers with threads resolved since message after, or 204.
// ponytail: poll loop; LISTEN/NOTIFY if reviewer counts make it hurt.
func (s *server) reviewEvents(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok || !s.allowReview(w, r, id, permTaskRead) {
		return
	}
	var p model.ReviewEventsParams
	if err := readQuery(r, &p); err != nil {
		writeBodyErr(w, err)
		return
	}
	timeout := min(time.Duration(max(p.Timeout, 0))*time.Second, maxEventsTimeout)
	started := s.st.Now().UTC().Truncate(time.Second)
	deadline := time.Now().Add(timeout)
	for {
		ev, err := s.st.ReviewEvents(r.Context(), id, p.After)
		if err != nil {
			if r.Context().Err() == nil {
				s.mapStoreErr(w, err)
			}
			return
		}
		fresh := len(ev.Messages) > 0
		for _, t := range ev.Threads {
			fresh = fresh || (t.ResolvedAt != nil && !t.ResolvedAt.Before(started))
		}
		if fresh || (!time.Now().Before(deadline) && len(ev.Threads) > 0) {
			writeJSON(w, http.StatusOK, ev)
			return
		}
		if !time.Now().Before(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(min(time.Second, time.Until(deadline))):
		}
	}
}

// nonNilSlice answers an empty list as [] rather than null.
func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// reviewRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var reviewRouteDocs = map[string]routeDoc{
	"POST /api/v1/reviews": {
		summary: "Open a review of a document or a task's change",
		request: model.OpenReviewInput{},
		responses: map[int]any{http.StatusCreated: model.Review{}, http.StatusForbidden: model.ErrorResponse{},
			http.StatusConflict: model.ErrorResponse{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"GET /api/v1/reviews": {
		summary:   "List reviews",
		responses: map[int]any{http.StatusOK: []model.Review{}},
		params:    model.ReviewListParams{},
	},
	"GET /api/v1/reviews/{id}": {
		summary:   "Get a review with its threads, messages and rounds, and for a change its open pull requests and gate",
		responses: map[int]any{http.StatusOK: model.Review{}},
	},
	"POST /api/v1/reviews/{id}/threads": {
		summary:   "Open a thread on a review",
		request:   model.OpenThreadInput{},
		responses: map[int]any{http.StatusCreated: model.ReviewThread{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/reviews/{id}/threads/{tid}/messages": {
		summary:   "Reply to a review thread",
		request:   model.ThreadReplyInput{},
		responses: map[int]any{http.StatusCreated: model.ReviewMessage{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/reviews/{id}/threads/{tid}/resolve": {
		summary:   "Resolve a review thread",
		request:   model.ThreadResolveInput{},
		responses: map[int]any{http.StatusOK: model.ReviewThread{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"GET /api/v1/docs/{id}/threads": {
		summary:   "List a document's threads, bare notes and review threads together",
		responses: map[int]any{http.StatusOK: []model.ReviewThread{}},
		params:    model.DocThreadsParams{},
	},
	"GET /api/v1/rules/{id}/threads": {
		summary:   "List a rule's threads, bare notes and review threads together",
		responses: map[int]any{http.StatusOK: []model.ReviewThread{}},
		params:    model.RuleThreadsParams{},
	},
	"POST /api/v1/docs/{id}/threads": {
		summary:   "Open a bare note on a document or one of its arranged rules",
		request:   model.OpenThreadInput{},
		responses: map[int]any{http.StatusCreated: model.ReviewThread{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/threads/{tid}/messages": {
		summary:   "Reply to any thread, a bare note included",
		request:   model.ThreadReplyInput{},
		responses: map[int]any{http.StatusCreated: model.ReviewMessage{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/threads/{tid}/resolve": {
		summary:   "Resolve any thread, a bare note included",
		request:   model.ThreadResolveInput{},
		responses: map[int]any{http.StatusOK: model.ReviewThread{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/reviews/{id}/rounds": {
		summary: "Submit a reviewer round (verdict set) or an author round (base_ref set, no verdict)",
		request: model.ReviewRoundInput{},
		responses: map[int]any{http.StatusCreated: model.Review{},
			http.StatusBadRequest: model.ErrorResponse{}, http.StatusForbidden: model.ErrorResponse{},
			http.StatusNotFound: model.ErrorResponse{}, http.StatusConflict: model.ErrorResponse{},
			http.StatusRequestEntityTooLarge: model.ErrorResponse{},
			http.StatusUnprocessableEntity:   model.ErrorResponse{}, http.StatusBadGateway: model.ErrorResponse{},
			http.StatusServiceUnavailable: model.ErrorResponse{}},
	},
	"GET /api/v1/reviews/{id}/rounds/{n}": {
		summary:   "Get one reviewer round of a review",
		responses: map[int]any{http.StatusOK: model.ReviewRound{}},
	},
	"PUT /api/v1/reviews/{id}/guide": {
		summary: "Propose the review's guide with the round's diff; the author only. Refused skims are listed, not fatal",
		request: model.GuideProposal{},
		responses: map[int]any{http.StatusOK: model.ReviewGuideResult{},
			http.StatusForbidden: model.ErrorResponse{}, http.StatusNotFound: model.ErrorResponse{}},
	},
	"GET /api/v1/reviews/{id}/guide": {
		summary:   "Get the review's guide; skims only with focused=true. 404 when none was proposed",
		responses: map[int]any{http.StatusOK: model.ReviewGuide{}, http.StatusNotFound: model.ErrorResponse{}},
		params:    model.ReviewGuideParams{},
	},
	"GET /api/v1/reviews/{id}/events": {
		summary:   "Long-poll a review for messages after a seq and threads resolved since; 204 when nothing arrives by the timeout",
		responses: map[int]any{http.StatusOK: model.ReviewEvents{}, http.StatusNoContent: nil},
		params:    model.ReviewEventsParams{},
	},
}
