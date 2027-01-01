// waitingdocs.go reads what waits on the signed-in person, and which documents
// are among it (WL-REQ-1998): the list Home and the project Overview start with.
package api

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// waitingOnCaller is the part of the reviews queue that waits on r's subject
// (WL-REQ-1765), narrowed by p, oldest first. It leaves out documents nobody
// has to decide on any more.
func (s *server) waitingOnCaller(r *http.Request, p model.ApprovalListParams) ([]model.AwaitingApproval, error) {
	if subjectFrom(r).ActorID == "" {
		return nil, nil
	}
	p.State = "awaiting"
	rows, err := s.st.ListApprovals(r.Context(), p)
	if err != nil {
		return nil, err
	}
	if err := s.addActs(r, each(rows)); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(a model.AwaitingApproval) bool {
		return a.WaitingOn != "you" || docOver(a.Doc)
	}), nil
}

// docOver reports whether d is deleted or has a status no decision changes.
func docOver(d *model.ApprovalDoc) bool {
	return d != nil && (d.Deleted || slices.Contains([]string{"withdrawn", "superseded", "executed"}, d.Status))
}

// waitingDocuments is the documents among rows, what waitingOnCaller answered,
// longest submitted first. A document with several approvals is listed once.
func (s *server) waitingDocuments(ctx context.Context, rows []model.AwaitingApproval) ([]model.WaitingDocument, error) {
	var ids []int64
	for _, a := range rows {
		if a.Doc != nil {
			ids = append(ids, a.ID)
		}
	}
	submissions, err := s.st.DocSubmissions(ctx, docSource, ids)
	if err != nil {
		return nil, err
	}
	var out []model.WaitingDocument
	at := map[string]int{}
	for _, a := range rows {
		if a.Doc == nil {
			continue
		}
		needsReviewer := a.Decide.Reason == errOwnWork
		if i, ok := at[a.EntityID]; ok {
			out[i].NeedsReviewer = out[i].NeedsReviewer && needsReviewer
			continue
		}
		at[a.EntityID] = len(out)
		d := model.WaitingDocument{
			Ref: a.EntityRef, Title: a.Title, Kind: a.Doc.Kind, URL: a.URL + "#review",
			Project: a.Project, ProjectName: a.ProjectName,
			SubmittedAt: a.CreatedAt, NeedsReviewer: needsReviewer,
		}
		if sub, ok := submissions[a.ID]; ok {
			sub.By.Name = cmp.Or(sub.By.Name, sub.By.ID)
			d.SubmittedBy, d.SubmittedAt = &sub.By, sub.At
		}
		out = append(out, d)
	}
	slices.SortStableFunc(out, func(a, b model.WaitingDocument) int { return a.SubmittedAt.Compare(b.SubmittedAt) })
	return out, nil
}
