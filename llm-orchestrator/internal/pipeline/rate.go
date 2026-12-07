// Delivery rate: what each story of a run ended as and, when it did not
// reach the base, the one cause bucket that kept it out. A run can finish
// "succeeded" with nothing integrated; the rate makes that visible.

package pipeline

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"llm-orchestrator/internal/quality"
)

// Story outcomes, from the base's point of view.
const (
	OutcomeIntegrated = "integrada"
	OutcomeStacked    = "pilha" // review stack or pull request: awaiting a person
	OutcomeBlocked    = "bloqueada"
	OutcomeSkipped    = "pulada" // a dependency did not make it
	OutcomeWaiting    = "aguardando"
	OutcomeCanceled   = "cancelada"
	OutcomeFailed     = "falhou"
	OutcomeNotStarted = "não iniciada" // the run stopped before reaching it
	OutcomeRunning    = "em andamento"
)

// Cause buckets: the primary reason a story stayed out of the base, named for
// what has to change before running it again.
const (
	BucketEnvironment = "ambiente"
	BucketEvidence    = "evidência"
	BucketReview      = "revisão"
	BucketCode        = "código"
	BucketCascade     = "cascata"
	BucketDecision    = "decisão"
	BucketOther       = "outro"
)

// bucketOrder breaks ties when listing buckets with the same count.
var bucketOrder = []string{BucketCascade, BucketEvidence, BucketEnvironment, BucketCode, BucketReview, BucketDecision, BucketOther}

// StoryDelivery is one story's line in the delivery rate.
type StoryDelivery struct {
	Story   string `json:"story"`
	Outcome string `json:"outcome"`
	Cause   string `json:"cause,omitempty"`
}

// DeliveryRate summarizes how many stories of a run reached the base and why
// the others did not.
type DeliveryRate struct {
	Total      int `json:"total"`
	Integrated int `json:"integrated"`
	Stacked    int `json:"stacked"`
	// Out are the stories neither integrated nor stacked; Causes splits them
	// by bucket.
	Out      int             `json:"out"`
	Percent  int             `json:"percent"`
	Outcomes map[string]int  `json:"outcomes"`
	Causes   map[string]int  `json:"causes,omitempty"`
	Stories  []StoryDelivery `json:"stories"`
	Summary  string          `json:"summary"`
}

// storyOutcome classifies one story: its outcome and, when it is out of the
// base, the primary cause bucket. Integrated and stacked stories have no
// cause, and neither has a story still running.
func storyOutcome(st StoryRun) (outcome, cause string) {
	switch {
	case st.Integration == IntegrationIntegrated:
		return OutcomeIntegrated, ""
	case st.Integration == IntegrationStacked || st.Integration == IntegrationAwaitingReview:
		return OutcomeStacked, ""
	case st.Status == StepSkipped:
		return OutcomeSkipped, BucketCascade
	case st.Status == StepWaiting:
		return OutcomeWaiting, BucketDecision
	case st.Status == StepRunning:
		return OutcomeRunning, ""
	case st.Status == StepPending || st.Status == "":
		// It never ran: no cause of its own, only the run that stopped.
		return OutcomeNotStarted, BucketOther
	case st.Status == StepCanceled:
		return OutcomeCanceled, storyCause(st)
	case st.Status == StepFailed:
		return OutcomeFailed, storyCause(st)
	}
	return OutcomeBlocked, storyCause(st)
}

// storyCause picks the primary bucket of a story that did not reach the base
// from what the run recorded. Signals are gathered first and ranked after, so
// the order of the steps never changes the answer: an environment that was
// down hides everything after it; a command that failed on the story's code
// comes before a review's opinion; missing evidence only counts when nothing
// harder explains the outcome.
func storyCause(st StoryRun) string {
	if st.Status == StepSkipped || strings.HasPrefix(st.IntegrationNote, dependsPrefix) {
		return BucketCascade
	}
	if st.Status == StepWaiting {
		return BucketDecision
	}
	var env, code, review, evidence bool
	for _, s := range st.Steps {
		if s.Status == StepFailed || s.Status == StepWarning {
			switch s.FailureClass {
			case FailureInfra, FailureProvider:
				env = true
			case FailureFormat:
				evidence = true
			}
			for _, c := range s.Checks {
				switch {
				case c.Passed:
				case c.TimedOut:
					env = true
				default:
					code = true
				}
			}
			for _, is := range s.Issues {
				switch {
				case is.Infra || is.Origin == "preexistente":
					// A failure the base already had is not the story's code:
					// running the story again does not fix it either.
					env = true
				case is.Class != "":
					code = true
				default:
					review = true
				}
			}
		}
		switch {
		case s.Validation == ValidationInconclusive:
			evidence = true
		case s.Validation == ValidationFailed && s.Soft:
			review = true
		case s.Validation == ValidationFailed && s.Executable && len(s.Issues) == 0:
			code = true
		}
	}
	for _, c := range st.Causes {
		switch c.Status {
		case causeInfra, causePreexisting:
			env = true
		case causeUnverified:
			evidence = true
		}
	}
	for _, a := range st.Acceptance {
		switch a.Status {
		case ScenarioRejected:
			code = true
		case ScenarioNoEvidence, ScenarioInvalidated:
			evidence = true
		}
	}
	for _, t := range st.Trace {
		switch t.Status {
		case quality.TraceFailed:
			code = true
		case quality.TraceExitOnly, quality.TraceNoReport, quality.TraceNotRun, quality.TraceMissing:
			evidence = true
		}
	}
	switch cmpValidation(st.Validation) {
	case ValidationInconclusive:
		evidence = true
	case ValidationNotEvaluated:
		// Finished without any verdict behind it: nothing proved it.
		evidence = evidence || st.Status == StepDone || st.Status == StepWarning
	}
	switch {
	case env:
		return BucketEnvironment
	case code:
		return BucketCode
	case review:
		return BucketReview
	case evidence:
		return BucketEvidence
	case st.Baseline != nil && len(st.Baseline.Unavailable) > 0:
		return BucketEnvironment
	}
	// Approved but kept out at the base: the promotion's reason says why.
	note := strings.ToLower(st.IntegrationNote)
	switch {
	case strings.Contains(note, "falhou"):
		return BucketCode
	case strings.Contains(note, "sem validação") || strings.Contains(note, "nenhum comando") || strings.Contains(note, "inconclusiva"):
		return BucketEvidence
	case strings.Contains(note, "ressalvas"):
		return BucketReview
	}
	return BucketOther
}

// deliveryRate classifies every story of a run.
func deliveryRate(stories []StoryRun) DeliveryRate {
	r := DeliveryRate{Total: len(stories), Outcomes: map[string]int{}, Causes: map[string]int{}}
	for i, st := range stories {
		outcome, cause := storyOutcome(st)
		r.Outcomes[outcome]++
		switch outcome {
		case OutcomeIntegrated:
			r.Integrated++
		case OutcomeStacked:
			r.Stacked++
		case OutcomeRunning:
		default:
			r.Out++
			r.Causes[cause]++
		}
		r.Stories = append(r.Stories, StoryDelivery{Story: cmp.Or(st.ID, st.Title, fmt.Sprintf("US-%d", i+1)), Outcome: outcome, Cause: cause})
	}
	if r.Total > 0 {
		r.Percent = r.Integrated * 100 / r.Total
	}
	if len(r.Causes) == 0 {
		r.Causes = nil
	}
	r.Summary = r.summary()
	return r
}

// summary is the rate in one line: "3 de 12 integradas (25%) · 2 na pilha ·
// 7 fora: 4 cascata, 2 evidência, 1 ambiente".
func (r DeliveryRate) summary() string {
	parts := []string{fmt.Sprintf("%d de %d integrada(s) (%d%%)", r.Integrated, r.Total, r.Percent)}
	if r.Stacked > 0 {
		parts = append(parts, fmt.Sprintf("%d na pilha", r.Stacked))
	}
	if r.Out > 0 {
		parts = append(parts, fmt.Sprintf("%d fora: %s", r.Out, strings.Join(r.causeList(), ", ")))
	}
	return strings.Join(parts, " · ")
}

// causeList names the buckets, most frequent first.
func (r DeliveryRate) causeList() []string {
	buckets := make([]string, 0, len(r.Causes))
	for b := range r.Causes {
		buckets = append(buckets, b)
	}
	slices.SortFunc(buckets, func(a, b string) int {
		return cmp.Or(r.Causes[b]-r.Causes[a], slices.Index(bucketOrder, a)-slices.Index(bucketOrder, b))
	})
	out := make([]string, len(buckets))
	for i, b := range buckets {
		out[i] = fmt.Sprintf("%d %s", r.Causes[b], b)
	}
	return out
}

// runRate is the delivery rate of a finished story run; nil for a run still
// going, a code health run or a simulation, where it would mean nothing.
func runRate(run Run) *DeliveryRate {
	if run.Running || run.Kind != "" || run.DryRun || run.StartedAt == nil || len(run.Stories) == 0 {
		return nil
	}
	r := deliveryRate(run.Stories)
	return &r
}

// minRerunsToWarn is how many earlier runs a story needs before a repeated
// cause is worth a warning: one or two retries are normal, the third one
// stopping for the same reason is money spent on the same wall.
const minRerunsToWarn = 3

// minStreakToWarn is how many consecutive earlier runs must end with the
// same cause.
const minStreakToWarn = 2

// carryHistory records on a new story run how its previous run ended (prev,
// the same story in the repository's last run), so a story stopping again
// and again for the same reason is noticed.
func carryHistory(next *StoryRun, prev StoryRun) {
	next.LastCause, next.CauseStreak = prev.LastCause, prev.CauseStreak
	outcome, cause := storyOutcome(prev)
	switch outcome {
	case OutcomeIntegrated, OutcomeStacked:
		next.LastCause, next.CauseStreak = "", 0
	case OutcomeNotStarted, OutcomeRunning, OutcomeCanceled:
		// The run never judged it: the history neither grows nor breaks.
	default:
		if prev.LastCause == cause {
			next.CauseStreak = prev.CauseStreak + 1
		} else {
			next.LastCause, next.CauseStreak = cause, 1
		}
	}
}

// rerunWarning says, before a story spends again, that its earlier runs kept
// stopping for the same cause. It never blocks: a person may have fixed the
// cause outside the run. Empty when there is nothing to warn about.
func rerunWarning(st StoryRun) string {
	earlier := st.Runs - 1 // Runs counts this run too
	if earlier < minRerunsToWarn || st.CauseStreak < minStreakToWarn || st.LastCause == "" || st.LastCause == BucketDecision {
		// Waiting for a decision is answered between runs: running again is
		// how the answer takes effect.
		return ""
	}
	msg := fmt.Sprintf("%s já rodou %d vez(es) e parou por %s nas últimas %d; revise a causa antes de gastar de novo",
		cmp.Or(st.ID, st.Title), earlier, st.LastCause, st.CauseStreak)
	if u := st.UsageAll; u != nil && u.CostObservedUSD+u.CostEstimatedUSD > 0 {
		msg += fmt.Sprintf(" (US$ %.2f até agora)", u.CostObservedUSD+u.CostEstimatedUSD)
	}
	return msg + "."
}
