// Package demand turns one owner's verified polling into dispatch demand.
//
// Only the opt-in controller command runs it, through package controller, and it
// reads GitHub there. Periodic routing does not use it. Its demand starts
// a guest only on a host whose config sets start_guests.
package demand

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/morhaf-ko/zerobill/internal/collect"
	"github.com/morhaf-ko/zerobill/internal/dispatch"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// Source is one owner's collector, with its own credential, and enrollment.
type Source struct {
	Collector *collect.Collector
	Scope     collect.QueueScope
	// Profile is the one fixed size every job on the shared label gets.
	Profile string
}

// Read polls the owner once. Withheld repositories travel in the demand, so the
// next accepted lease withdraws their unused listeners. The queue says why. On an
// error the caller leaves the owner out of the next Tick, so its unused listeners
// expire and, for the infrastructure owner, Casa gets nothing new.
//
// Each owner is read separately, so one that fails or hangs delays no other.
func (s Source) Read(ctx context.Context) (dispatch.Demand, collect.Queue, error) {
	if s.Collector == nil || s.Profile == "" {
		return dispatch.Demand{}, collect.Queue{}, errors.New("demand: collector and profile required")
	}
	c := *s.Collector
	c.GH = c.GH.WithContext(ctx)
	q, err := c.VerifiedQueue(s.Scope)
	if err != nil {
		return dispatch.Demand{}, collect.Queue{}, err
	}
	d := dispatch.Demand{Infrastructure: q.Infrastructure, Withheld: slices.Sorted(maps.Keys(q.Withheld))}
	for _, j := range q.Jobs {
		d.Jobs = append(d.Jobs, supervisor.Job{Repo: j.Repo, Run: j.RunID, ID: j.JobID, Attempt: j.Attempt, Profile: s.Profile})
	}
	return d, q, nil
}
