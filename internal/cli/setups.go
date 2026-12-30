// setups.go is the client and the tables for agent setups: the recommended
// agent, model and effort per task kind, and the trials behind it.
package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// RecordSetupTrials calls POST /api/v1/projects/{id}/setup-trials.
func (c *Client) RecordSetupTrials(ctx context.Context, id string, in model.SetupTrialsInput) (model.SetupTrialsResult, []byte, error) {
	return doJSON[model.SetupTrialsResult](ctx, c, http.MethodPost,
		"/api/v1/projects/"+url.PathEscape(id)+"/setup-trials", in, "setup trials")
}

// ProjectSetups calls GET /api/v1/projects/{id}/setups.
func (c *Client) ProjectSetups(ctx context.Context, id string) (model.SetupRecommendations, []byte, error) {
	return doJSON[model.SetupRecommendations](ctx, c, http.MethodGet,
		"/api/v1/projects/"+url.PathEscape(id)+"/setups", nil, "setups")
}

// SetupTrialsRender confirms what a batch of trials changed.
func SetupTrialsRender(w io.Writer, r model.SetupTrialsResult) {
	fmt.Fprintf(w, "batch %s: %d added, %d updated, %d unchanged\n", r.Batch, r.Added, r.Updated, r.Unchanged)
}

// SetupsRender prints the recommended setup per task kind, then the evidence
// for every setup that was compared.
func SetupsRender(w io.Writer, recs model.SetupRecommendations) {
	if len(recs.Kinds) > 0 {
		fmt.Fprintf(w, "baseline: %s\n\n", recs.Kinds[0].Baseline)
	}
	t := newTable(column{header: "KIND"}, column{header: "USE"}, column{header: "LIMIT"}, titleColumn("WHY"))
	evidence := false
	for _, r := range recs.Kinds {
		use := "-"
		if r.Setup != nil {
			use = r.Setup.String()
		}
		why := r.Reason
		if r.Note != "" {
			why += "; " + r.Note
		}
		t.add(r.Kind, use, setupLimit(r), why)
		evidence = evidence || len(r.Evidence) > 0
	}
	t.flush(w)
	if evidence {
		fmt.Fprintln(w)
		setupEvidenceTable(w, recs)
	}
}

// setupLimit is how many percentage points lower a cheaper setup's pass rate
// may be, and whether the project set that itself.
func setupLimit(r model.SetupRecommendation) string {
	origin := "set"
	if r.RiskDefault {
		origin = "default"
	}
	return fmt.Sprintf("%s points (%s)", strconv.FormatFloat(-r.RiskPoints, 'f', -1, 64), origin)
}

// BriefSetupRender prints the recommended setup and its evidence in one line.
// A second line follows when another setup passes clearly more often, and when
// the lease was claimed for something else.
func BriefSetupRender(w io.Writer, b model.Brief) {
	r := b.Setup
	if r != nil {
		switch {
		case r.Setup == nil:
			fmt.Fprintf(w, "setup: no recommendation, %s\n", r.Reason)
		case r.Status == model.SetupCheaper:
			fmt.Fprintf(w, "setup: use %s: %s; limit %s\n", r.Setup, r.Reason, setupLimit(*r))
		default:
			fmt.Fprintf(w, "setup: use %s, the baseline: %s; limit %s\n", r.Setup, r.Reason, setupLimit(*r))
		}
		if r.Note != "" {
			fmt.Fprintf(w, "  note: %s\n", r.Note)
		}
	}
	if b.Lease != nil && b.Lease.Setup != nil && (r == nil || r.Setup == nil || *r.Setup != *b.Lease.Setup) {
		fmt.Fprintf(w, "  this lease was claimed for %s\n", b.Lease.Setup)
	}
}

// ClaimSetupLine says which setup a claim recorded, and nothing when it
// recorded none.
func ClaimSetupLine(w io.Writer, setup *model.Setup, chosen bool) {
	switch {
	case setup == nil:
	case chosen:
		fmt.Fprintf(w, "setup: %s, as you stated\n", setup)
	default:
		fmt.Fprintf(w, "setup: use %s (why: lode project setups)\n", setup)
	}
}

func setupEvidenceTable(w io.Writer, recs model.SetupRecommendations) {
	t := newTable(column{header: "KIND"}, column{header: "COMPARED"}, column{header: "SHARED TASKS"},
		column{header: "PASSED"}, column{header: "BASELINE"}, column{header: "AT WORST"},
		column{header: "COST/PASS"}, column{header: "BASELINE"}, column{header: "VERDICT"})
	for _, r := range recs.Kinds {
		for _, e := range r.Evidence {
			passed, base, worst := "-", "-", "-"
			if e.Tasks > 0 {
				passed, base = sharePercent(e.PassRate), sharePercent(e.BaselinePassRate)
				worst = fmt.Sprintf("%+.1f points", e.LowerBound*100)
			}
			tasks := strconv.Itoa(e.Tasks)
			if e.NeitherPassed > 0 {
				tasks += fmt.Sprintf(" (neither passed %d)", e.NeitherPassed)
			}
			t.add(r.Kind, e.Setup.String(), tasks, passed, base, worst,
				moneyIn(e.CostPerPass, e.Currency), moneyIn(e.BaselineCostPerPass, e.Currency),
				strings.ReplaceAll(e.Verdict, "_", " "))
		}
	}
	t.flush(w)
}

func sharePercent(share float64) string { return fmt.Sprintf("%.0f%%", share*100) }

// moneyIn is an amount with its currency, or "-" when there is none.
func moneyIn(amount, currency string) string {
	if amount == "" {
		return "-"
	}
	return Money(amount) + " " + currency
}
