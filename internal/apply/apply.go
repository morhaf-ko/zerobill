// Package apply writes the chosen runner label to repository variables.
package apply

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/github"
	"github.com/morhaf-ko/zerobill/internal/policy"
)

// Writer sets repository variables through the GitHub REST API.
type Writer struct {
	GH *github.Client
	// SelfHosted lists the self-hosted labels. A long queue on them is normal, so a
	// rerun counts as done once its jobs queue there.
	SelfHosted []string
	// Keep reports runs that must not be force-cancelled.
	Keep func(collect.Run) bool
	// Admit, when set, refuses a replacement label for a run.
	Admit   func(collect.Run, string) error
	checked map[variableKey]variableCheck
}

type variableKey struct{ repo, name string }

type variableCheck struct {
	label string
	at    time.Time
}

// Reconcile checks stable variables every five minutes and checks changes immediately.
func (w *Writer) Reconcile(repo, name, label string, now time.Time, force bool) (bool, error) {
	key := variableKey{repo, name}
	if prior, ok := w.checked[key]; ok && !force && prior.label == label &&
		!now.Before(prior.at) && now.Sub(prior.at) < 5*time.Minute {
		return false, nil
	}
	delete(w.checked, key)
	changed, err := w.set(repo, name, label, !force)
	if err != nil {
		return false, err
	}
	if w.checked == nil {
		w.checked = make(map[variableKey]variableCheck)
	}
	w.checked[key] = variableCheck{label, now}
	return changed, nil
}

// Verify reads the variable again, unconditionally, and fails unless it holds
// label. A successful or remembered write is not that evidence. On failure the
// next check reads and writes the variable again.
func (w *Writer) Verify(repo, name, label string) error {
	current, err := w.variable(repo, name)
	if err == nil && current != label {
		// The value read is not repeated: anyone who can write the variable sets it.
		err = fmt.Errorf("%s does not hold %q", name, label)
	}
	if err != nil {
		w.Forget(repo, name)
	}
	return err
}

// Read returns the variable from fresh reads, or nil when the repository has none.
// GitHub answers 404 both for a missing variable and for a repository the token
// cannot see, so absence counts only when a complete listing succeeds without it.
func (w *Writer) Read(repo, name string) (*string, error) {
	value, err := w.variable(repo, name)
	switch {
	case err == nil:
		return &value, nil
	case !github.IsNotFound(err):
		return nil, err
	}
	total, seen, found := -1, 0, false
	err = w.GH.Paginate("/repos/"+repo+"/actions/variables?per_page=30", func(raw []byte) error {
		var page struct {
			Total     *int `json:"total_count"`
			Variables []struct {
				Name string `json:"name"`
			} `json:"variables"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return err
		}
		if page.Total == nil {
			return errors.New("variable count is missing")
		}
		total = *page.Total
		for _, v := range page.Variables {
			seen++
			found = found || strings.EqualFold(v.Name, name)
		}
		return nil
	})
	if err == nil && (found || seen != total) {
		err = errors.New("the listing does not confirm it")
	}
	if err != nil {
		return nil, fmt.Errorf("cannot tell whether %s is absent: %w", name, err)
	}
	return nil, nil
}

// Forget removes the observation for a variable no longer managed by this writer.
func (w *Writer) Forget(repo, name string) {
	delete(w.checked, variableKey{repo, name})
}

func (w *Writer) variable(repo, name string) (string, error) {
	var current struct {
		Value string `json:"value"`
	}
	err := w.GH.Get("/repos/"+repo+"/actions/variables/"+url.PathEscape(name), &current)
	return current.Value, err
}

// Set sets the Actions variable name in repo, owner/name, to label, writing
// only when it differs. It reports whether it wrote.
func (w *Writer) Set(repo, name, label string) (bool, error) {
	return w.set(repo, name, label, false)
}

func (w *Writer) set(repo, name, label string, conditional bool) (bool, error) {
	base := "/repos/" + repo + "/actions/variables"
	path := base + "/" + url.PathEscape(name)
	body := map[string]string{"name": name, "value": label}
	var current struct {
		Value string `json:"value"`
	}
	get := w.GH.Get
	if conditional {
		get = w.GH.ConditionalGet
	}
	err := get(path, &current)
	switch {
	case github.IsNotFound(err):
		return true, w.GH.Send(http.MethodPost, base, body)
	case err != nil:
		return false, err
	case current.Value == label:
		return false, nil
	default:
		return true, w.GH.Send(http.MethodPatch, path, body)
	}
}

// State is what run keeps between intervals.
type State struct {
	// Alerts records successful low-capacity warnings for the owner and UTC billing month.
	Alerts     map[string]bool `json:"alerts,omitempty"`
	AlertMonth string          `json:"alert_month,omitempty"`
	AlertOwner string          `json:"alert_owner,omitempty"`
	// Routes holds the label applied per route, for the minimum hold.
	Routes map[string]policy.Applied `json:"routes,omitempty"`
	// PoolLabels holds every label that has named the dynamic pool, in lower case.
	// Jobs on one are never recovered, even after the config drops or reuses it.
	PoolLabels map[string]bool `json:"pool_labels,omitempty"`
	// HostedVariables records each CI_RUNNER that hosted-first routing has written,
	// by owner/name in lower case.
	HostedVariables map[string]HostedVariable `json:"hosted_variables,omitempty"`
	// StaleRoutes records warnings sent for hosted-first routes that could not be updated.
	StaleRoutes map[string]bool `json:"stale_routes,omitempty"`
	// Stalled holds when the self-hosted runner last had a queue stall with no
	// runner online; it is cleared when one is online.
	Stalled map[string]time.Time `json:"stalled,omitempty"`
	// IdleSince holds when a runner with the label was first seen idle in the
	// current unbroken run of checks. Warm marks labels whose pool kept an idle
	// runner across two checks, so its return shows up without a probe job.
	IdleSince map[string]time.Time `json:"idle_since,omitempty"`
	// OnlineAt holds when a self-hosted pool last had a runner online.
	OnlineAt map[string]time.Time `json:"online_at,omitempty"`
	Warm     map[string]bool      `json:"warm,omitempty"`
	// Cancelled holds pending recoveries and failures awaiting operator attention.
	Cancelled map[string]Moved `json:"cancelled,omitempty"`
	// Rerun holds handled runs, including externally completed attempts, to prevent loops.
	Rerun         map[string]Moved        `json:"rerun,omitempty"`
	RecoverySkips map[string]recoverySkip `json:"recovery_skips,omitempty"`
}

// HostedVariable is one repository's CI_RUNNER under hosted-first routing.
// Previous comes from GitHub and is untrusted: never log or send it.
type HostedVariable struct {
	// Previous is the value before the first write; nil means there was no variable.
	Previous *string `json:"previous"`
	// Unverified is the label of the last write that no read has confirmed.
	Unverified string `json:"unverified,omitempty"`
	// Resumed means a read confirmed the usual route after the repository left the list.
	Resumed bool `json:"resumed,omitempty"`
	// Restored means a read since then found Previous again. Until it does, Previous
	// is the only baseline and enrolling again keeps it.
	Restored bool `json:"restored,omitempty"`
	// Notified is the rollback warning last sent to the webhook.
	Notified string `json:"notified,omitempty"`
}

// Reported reports whether why was already recorded for this attempt of a run,
// and keeps that record from expiring.
func (st *State) Reported(key string, attempt int, why string, now time.Time) bool {
	skip, ok := st.RecoverySkips[key]
	if !ok || skip.Attempt != attempt || !skip.Reasons[why] {
		return false
	}
	skip.Seen = now
	st.RecoverySkips[key] = skip
	return true
}

// Record remembers that why was reported for this attempt of a run.
func (st *State) Record(key string, attempt int, why string, now time.Time) {
	if st.RecoverySkips == nil {
		st.RecoverySkips = map[string]recoverySkip{}
	}
	skip := st.RecoverySkips[key]
	if skip.Attempt != attempt || skip.Reasons == nil {
		skip = recoverySkip{Attempt: attempt, Reasons: map[string]bool{}}
	}
	skip.Seen, skip.Reasons[why] = now, true
	st.RecoverySkips[key] = skip
}

type recoverySkip struct {
	Attempt int             `json:"attempt"`
	Seen    time.Time       `json:"seen"`
	Reasons map[string]bool `json:"reasons"`
}

// Moved tracks one owned recovery. Empty Stage means normal cancellation was accepted.
type Moved struct {
	collect.Run
	At              time.Time     `json:"at"`
	Stage           string        `json:"stage,omitempty"`
	StageAt         time.Time     `json:"stage_at,omitempty"`
	Jobs            []MigratedJob `json:"jobs,omitempty"`
	Dependents      []string      `json:"dependents,omitempty"`
	LabelsConfirmed bool          `json:"labels_confirmed,omitempty"`
	Problem         string        `json:"problem,omitempty"`
	Alerted         bool          `json:"alerted,omitempty"`
}

// LoadState reads run state; a missing file means none.
func LoadState(path string) (State, error) {
	var st State
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s: %w", path, err)
	}
	return st, nil
}

// SaveState records run state.
func SaveState(path string, st State) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, raw)
}
