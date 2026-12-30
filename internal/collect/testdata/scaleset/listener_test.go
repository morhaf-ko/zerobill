package feasibility

import (
	"context"
	"errors"
	"slices"
	"testing"

	s "github.com/actions/scaleset"
	l "github.com/actions/scaleset/listener"
)

type probe struct {
	listener           *l.Listener
	limits, acks, seen []int
	calls, initial     int
}

func (p *probe) Session() s.RunnerScaleSetSession {
	return s.RunnerScaleSetSession{SessionID: [16]byte{1}, Statistics: &s.RunnerScaleSetStatistic{TotalAssignedJobs: p.initial}}
}
func (p *probe) AcquireJobs(context.Context, []int64) ([]int64, error) { p.calls++; return nil, nil }
func (p *probe) DeleteMessage(_ context.Context, id int) error {
	p.acks = append(p.acks, id)
	return nil
}

var offline = errors.New("offline")

func (p *probe) GetMessage(_ context.Context, last, capacity int) (*s.RunnerScaleSetMessage, error) {
	p.limits = append(p.limits, capacity)
	switch len(p.limits) {
	case 1:
		p.listener.SetMaxRunners(0)
		return &s.RunnerScaleSetMessage{MessageID: 7, Statistics: &s.RunnerScaleSetStatistic{TotalAssignedJobs: 2}, JobAvailableMessages: []*s.JobAvailable{{JobMessageBase: s.JobMessageBase{RunnerRequestID: 9}}}}, nil
	case 2:
		return nil, nil
	default:
		return nil, offline
	}
}
func (p *probe) Scale(_ context.Context, m *s.RunnerScaleSetMessage) error {
	if m != nil {
		p.seen = append(p.seen, m.Statistics.TotalAssignedJobs)
	}
	return nil
}
func TestDrop(t *testing.T) {
	p := &probe{initial: 1}
	var err error
	p.listener, err = l.New(p, l.Config{ScaleSetID: 1, MaxRunners: 3})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = p.listener.Run(context.Background(), p); !errors.Is(err, offline) {
			t.Fatal(err)
		}
	}
	t.Log(p.limits, p.acks, p.seen, p.calls)
	if !slices.Equal(p.limits, []int{3, 0, 0, 0}) || !slices.Equal(p.acks, []int{7}) || !slices.Equal(p.seen, []int{1, 2, 1}) || p.calls != 0 {
		t.Fail()
	}
}

func TestColdLimit(t *testing.T) {
	for _, limit := range []int{0, 3} {
		p := new(probe)
		var err error
		p.listener, err = l.New(p, l.Config{ScaleSetID: 1, MaxRunners: limit})
		if err != nil {
			t.Fatal(err)
		}
		if err = p.listener.Run(context.Background(), p); !errors.Is(err, offline) {
			t.Fatal(err)
		}
		if p.limits[0] != limit {
			t.Fatalf("first request %v", p.limits)
		}
	}
}
