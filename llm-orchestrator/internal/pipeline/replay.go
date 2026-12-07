// Replay: judging a recorded run again with the current rules, without
// calling any model or running any command.

package pipeline

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// StoryReplay is what the current rules make of one recorded story: the
// validation it had, the one it would have now, and what changed.
type StoryReplay struct {
	Story    int        `json:"story"`
	ID       string     `json:"id,omitempty"`
	Title    string     `json:"title,omitempty"`
	Recorded Validation `json:"recorded"`
	Replayed Validation `json:"replayed"`
	// Changes are the judgments that differ, each as "what: before → now".
	Changes []string `json:"changes,omitempty"`
}

// ReadJournal reads a saved run from a journal file's content.
func ReadJournal(data []byte) (Run, error) {
	var j journal
	if err := json.Unmarshal(data, &j); err != nil {
		return Run{}, fmt.Errorf("journal ilegível: %w", err)
	}
	if len(j.Run.Stories) == 0 {
		return Run{}, fmt.Errorf("o journal não tem nenhuma US")
	}
	return j.Run, nil
}

// ReplayRun judges each developed story of a recorded run again, from the
// evidence the run saved: QA's answer against the executed cases, who owns
// each missing test, which outcomes are a review's and which a command's,
// and the story's validation. The agents' answers and the commands' results
// are taken as recorded, so it shows in seconds what a change to the rules
// does to a real case; it cannot show what the agents would do differently.
// stack applies the review-stack policy.
func ReplayRun(run Run, stages []Stage, stack bool) []StoryReplay {
	o := &Orchestrator{stages: stages, baseStages: stages}
	var out []StoryReplay
	for si, st := range run.Stories {
		if st.Status != StepDone && st.Status != StepWarning {
			continue
		}
		r := StoryReplay{Story: si, ID: st.ID, Title: st.Title, Recorded: cmpValidation(st.Validation)}
		steps := slices.Clone(st.Steps)
		plan := fullPlan(stages, "default")
		if st.Plan != nil {
			plan = *st.Plan
			plan.Acceptance = slices.Clone(plan.Acceptance)
			numberScenarios(plan.Acceptance)
		}
		for _, stage := range stages {
			if stage.Acceptor {
				r.Changes = append(r.Changes, replayAcceptance(steps, stage, st, plan, stages)...)
			}
		}
		for i := range steps {
			s := &steps[i]
			if s.Validation != ValidationFailed && s.Validation != ValidationInconclusive {
				continue
			}
			stage, ok := o.lookupStage(s.ID)
			if !ok {
				continue
			}
			s.Executable = executableGate(stage)
			s.Soft = !s.Executable && !slices.ContainsFunc(st.Steps, func(other Step) bool {
				return retryStageID(other) == s.ID && other.Status == StepWarning &&
					slices.ContainsFunc(other.Issues, func(is Issue) bool { return is.Class != "" || is.Infra })
			})
		}
		for i := range steps {
			if stage, ok := o.lookupStage(steps[i].ID); ok && steps[i].Validation == ValidationPassed {
				steps[i].Executable = executableGate(stage)
			}
		}
		for _, t := range st.Trace {
			if t.Found() {
				continue
			}
			owner := o.assignTrace(t, plan)
			for _, c := range st.Causes {
				if c.Status != causeFixed && strings.HasPrefix(c.Title, "Testes da especificação sem implementação") && c.Owner != "" && c.Owner != owner {
					r.Changes = append(r.Changes, fmt.Sprintf("teste %s sem implementação: pedido a %s → %s", t.ID, c.Owner, owner))
					break
				}
			}
		}
		v := storyValidation(steps)
		// As closeStory: an inconclusive story keeps its label and goes to
		// the stack as it is.
		if stack && reservedOnly(steps) && v == ValidationFailed {
			v = ValidationReserved
		}
		r.Replayed = v
		out = append(out, r)
	}
	return out
}

// replayAcceptance judges the functional QA's last recorded answer again
// and sets the gate's outcome on steps; it returns what changed.
func replayAcceptance(steps []Step, stage Stage, st StoryRun, plan Plan, stages []Stage) []string {
	gate := stepIndex(steps, stage.ID)
	if gate < 0 || steps[gate].Validation == "" {
		return nil
	}
	answer := ""
	for _, s := range st.Steps {
		if retryStageID(s) == stage.ID && s.Kind != "fix" && len(qaScenarios(s.Output)) > 0 {
			answer = s.Output
		}
	}
	if answer == "" {
		return nil
	}
	results, _ := judgePlanned(plan.Acceptance, qaScenarios(answer), st.Trace, lastChecks(st.Steps))
	var changes []string
	for _, now := range results {
		i := slices.IndexFunc(st.Acceptance, func(a ScenarioResult) bool {
			return a.ID == now.ID && (a.ID != "" || a.Criterion == now.Criterion)
		})
		if i >= 0 && st.Acceptance[i].Status != now.Status {
			changes = append(changes, fmt.Sprintf("cenário %s: %s → %s", cmpOrString(now.ID, now.Criterion), st.Acceptance[i].Status, now.Status))
		}
	}
	verdict, problem := readVerdict(answer, stages, plan)
	before := steps[gate].Validation
	switch {
	case problem != "":
		return changes // no valid verdict was recorded: the outcome stands
	case verdict.NeedsChanges() || slices.ContainsFunc(results, func(r ScenarioResult) bool { return r.Status == ScenarioRejected }):
		steps[gate].Validation = ValidationFailed
	case slices.ContainsFunc(results, func(r ScenarioResult) bool { return r.decides() && r.Status == ScenarioNoEvidence }):
		steps[gate].Validation = ValidationInconclusive
	default:
		steps[gate].Validation = ValidationPassed
	}
	if steps[gate].Validation != before {
		changes = append(changes, fmt.Sprintf("%s: %s → %s", stage.Title, before.Label(), steps[gate].Validation.Label()))
	}
	return changes
}
