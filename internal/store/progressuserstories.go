package store

import (
	"context"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/progress"
)

// ProjectProgressByUserStory reads every fact progress.DeriveByUserStory needs
// about projectID (WL-REQ-1844), for the reader subject: ProjectProgress with
// the project's user stories in place of its specs.
func (s *Store) ProjectProgressByUserStory(ctx context.Context, projectID, subject string) (progress.Input, error) {
	in := progress.Input{Project: projectID}
	if err := s.progressUserStories(ctx, &in); err != nil {
		return progress.Input{}, err
	}
	plans, err := s.progressPlanDocs(ctx, projectID, nil)
	if err != nil {
		return progress.Input{}, err
	}
	return s.progressWork(ctx, in, subject, plans)
}

// progressUserStories fills in's UserStories and NoUserStory, each in rule-number
// order. A user story is on the page from its first acceptance until it is
// withdrawn, with the heading last accepted: a newer draft changes neither. Its
// requirements are found as UserStoryCovered finds them, over `refines` edges
// through rules of any kind.
func (s *Store) progressUserStories(ctx context.Context, in *progress.Input) error {
	rows, err := s.db.QueryContext(ctx, `
WITH RECURSIVE story AS (
  SELECT r.id, r.number, `+ruleRefSQL("p", "r")+` AS ref, v.heading
    FROM rules r
    JOIN projects p ON p.id = r.project_id
    JOIN LATERAL (SELECT heading FROM rule_versions
                   WHERE rule_id = r.id AND accepted
                   ORDER BY version DESC LIMIT 1) v ON true
   WHERE r.project_id = $1 AND r.kind = '`+designdoc.RuleKindUserStory+`'
     AND r.status IN ('draft', 'accepted')
), refiner (story, rule_id) AS (
    SELECT st.id, e.from_rule FROM story st JOIN rule_edges e ON e.to_rule = st.id AND e.type = 'refines'
  UNION
    SELECT f.story, e.from_rule FROM refiner f JOIN rule_edges e ON e.to_rule = f.rule_id AND e.type = 'refines'
), requirement AS (
  SELECT r.id, r.number, `+ruleRefSQL("p", "r")+` AS ref, v.heading
    FROM rules r
    JOIN projects p ON p.id = r.project_id
    JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
   WHERE r.project_id = $1 AND `+liveRequirement("r")+`
)
SELECT st.ref, st.heading, coalesce(q.ref, ''), coalesce(q.heading, ''), st.number AS story_number, q.number
  FROM story st
  LEFT JOIN (refiner f JOIN requirement q ON q.id = f.rule_id) ON f.story = st.id
UNION ALL
SELECT '', '', q.ref, q.heading, NULL, q.number
  FROM requirement q
 WHERE NOT EXISTS (SELECT 1 FROM refiner f WHERE f.rule_id = q.id)
 ORDER BY 5 NULLS LAST, 6`, in.Project)
	if err != nil {
		return fmt.Errorf("progress user stories of %s: %w", in.Project, err)
	}
	defer rows.Close()

	for rows.Next() {
		var ref, title string
		var req progress.Section
		var storyNumber, number any
		if err := rows.Scan(&ref, &title, &req.Rule, &req.Heading, &storyNumber, &number); err != nil {
			return fmt.Errorf("scan progress user story: %w", err)
		}
		if ref == "" {
			in.NoUserStory = append(in.NoUserStory, req)
			continue
		}
		if n := len(in.UserStories); n == 0 || in.UserStories[n-1].Ref != ref {
			in.UserStories = append(in.UserStories, progress.UserStory{Ref: ref, Title: title})
		}
		if req.Rule != "" {
			last := &in.UserStories[len(in.UserStories)-1]
			last.Requirements = append(last.Requirements, req)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("progress user stories of %s: %w", in.Project, err)
	}
	return nil
}
