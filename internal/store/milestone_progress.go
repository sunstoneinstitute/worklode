package store

import "github.com/sunstoneinstitute/worklode/internal/model"

// liveDeliverableStates are the reported states WL-REQ-120 counts as "live" for
// a milestone's progress bucket. The publish gate reads the same map, so
// "live" means one thing everywhere.
var liveDeliverableStates = map[string]bool{
	"published": true,
	"updated":   true,
}

// ComputeMilestoneProgress derives WL-REQ-120's milestone progress from the
// children's states. taskStates are the milestone's tasks' State values;
// deliverableStates are its deliverables' ReportedState values, "" when
// nothing has reported or what is live lacks its sign-offs
// (signOffs.publishedStates). Closed means deliveredStateSet; live means
// published or updated.
func ComputeMilestoneProgress(taskStates, deliverableStates []string) model.MilestoneProgress {
	p := model.MilestoneProgress{
		TasksTotal:        len(taskStates),
		DeliverablesTotal: len(deliverableStates),
	}
	for _, st := range taskStates {
		if deliveredStateSet[st] {
			p.TasksClosed++
		}
	}
	for _, st := range deliverableStates {
		if liveDeliverableStates[st] {
			p.DeliverablesLive++
		}
	}
	return p
}
