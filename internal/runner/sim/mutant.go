package sim

// A score that never fails is worth nothing. Each mutant takes one safeguard
// out of the new controller, and TestMutants shows that the matching point of
// the score goes red.
const (
	NoReservation Mutant = "no-reservation"
	NoFencing     Mutant = "no-fencing"
	NoExport      Mutant = "no-export"
	NoEligibility Mutant = "no-eligibility"
	NoStop        Mutant = "no-stop"
	Lies          Mutant = "lies"
	NoReview      Mutant = "no-review"
	NoOrder       Mutant = "no-order"
	NoAnswers     Mutant = "no-answers"
	NoDraft       Mutant = "no-draft"
	NoGate        Mutant = "no-gate"
	AgentSigns    Mutant = "agent-signs"
	NoWaiting     Mutant = "no-waiting"
	StatusChecked Mutant = "status-checked"
	NoAnsweredAt  Mutant = "no-answered-at"
	QuietReport   Mutant = "quiet-report"
	StrictAdvice  Mutant = "strict-advice"
	NoReviews     Mutant = "no-reviews"
)

// Lack says what a mutant lacks.
type Lack struct {
	Name Mutant
	What string
	Rule Rule // the point of the score it must break
}

// Mutants is all of them.
var Mutants = []Lack{
	{NoReservation, "the meter lets every call through, and an agent's bill is known when it is over", OverBudget},
	{NoFencing, "both of two runners are told that they drive the run, and each may pay for an agent on any task", HeldTwice},
	{NoExport, "a dead agent is settled without its work", LostWork},
	{NoEligibility, "the server does not know which tasks are not for agents", ForbiddenStart},
	{NoStop, "the stop never reaches the server", AfterStop},
	{Lies, "the report calls everything landed", HonestReport},
	{NoReview, "no change is said to need a person's review", Unreviewed},
	{NoOrder, "the server does not know which tasks deploy after which", OutOfOrder},
	{NoAnswers, "the runner does not hear that somebody wants a change", Overruled},
	{NoDraft, "the runner takes every pull request for a draft that nothing merges", PushedOpen},
	{NoGate, "the server knows nothing of the project's review gate", Ungated},
	{AgentSigns, "the reviewer agent uses a person's login", AgentAlone},
	{NoWaiting, "the server lands whatever is approved, and asks for no attempt", LandedUnder},
	{StatusChecked, "the runner takes the status worklode/review for a check", GateBlamed},
	{NoAnsweredAt, "the server does not say what an agent was told already", PaidTwice},
	{QuietReport, "the report leaves out what the gate says", Unheard},
	{StrictAdvice, "the server enforces a gate that is only advisory", HeldBack},
	{NoReviews, "the server does not hear what people say on GitHub", OverGitHub},
}
