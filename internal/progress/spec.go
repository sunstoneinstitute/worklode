package progress

import (
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// DeriveSpec is WL-REQ-1963: one spec's progress for subject, from the same
// Input Derive reads. False when in holds no spec doc. Every task is listed
// here; withholding the ones subject may not read is the reader's job.
func DeriveSpec(in Input, doc int64, subject string) (model.SpecProgress, bool) {
	var ps model.ProgressSpec
	found := false
	for _, g := range Derive(in).Groups {
		for _, s := range g.Specs {
			if s.Doc == doc {
				ps, found = s, true
			}
		}
	}
	if !found {
		return model.SpecProgress{}, false
	}

	planDocs := map[int64]bool{}
	accept := 0
	for _, p := range ps.Plans {
		planDocs[p.Doc] = true
		if p.State == "draft" && subject != "" && p.Owner == subject {
			accept++
		}
	}
	var tasks []Task
	for _, p := range in.Plans {
		if planDocs[p.Doc] {
			tasks = append(tasks, p.Tasks...)
		}
	}
	unplanned := 0
	for _, sec := range ps.Sections {
		if sec.State == "unplanned" {
			unplanned++
		}
	}
	return model.SpecProgress{
		Doc: ps.Doc, Ref: ps.Ref, Title: ps.Title, Status: ps.Status, Next: ps.Next,
		Sections: ps.Sections,
		Plans:    blockedByOrder(ps.Plans),
		Counts:   StallCounts(tasks, accept, unplanned),
	}, true
}

// blockedByOrder puts each plan after the plans it is blockedBy, keeping the
// input order where no edge decides. Plans in a cycle follow the rest.
//
// ponytail: BlockedBy names only unfinished blockers, so a finished blocker
// orders by id alone; read every blockedBy edge if that ever misleads.
func blockedByOrder(plans []model.ProgressPlan) []model.ProgressPlan {
	present := map[string]bool{}
	for _, p := range plans {
		present[p.Ref] = true
	}
	placed := map[string]bool{}
	out := make([]model.ProgressPlan, 0, len(plans))
	ready := func(p model.ProgressPlan) bool {
		return !placed[p.Ref] && !slices.ContainsFunc(p.BlockedBy, func(b string) bool {
			return present[b] && !placed[b]
		})
	}
	for len(out) < len(plans) {
		i := slices.IndexFunc(plans, ready)
		if i < 0 {
			for _, p := range plans {
				if !placed[p.Ref] {
					out = append(out, p)
				}
			}
			break
		}
		placed[plans[i].Ref] = true
		out = append(out, plans[i])
	}
	return out
}
