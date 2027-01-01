package collect

import (
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
)

// state caches this month's (UTC) completed jobs.
type state struct {
	// Older caches cannot distinguish unpriced jobs. Re-fetch those attempts.
	PricingVersion int    `json:"pricing_version"`
	Month          string `json:"month"`
	// Jobs maps a completed job id to its runner labels and wall-clock minutes,
	// rounded up. Jobs that never reached a runner record zero minutes.
	Jobs map[string]jobRecord `json:"jobs"`
	// Runs marks run attempts ("id/attempt") whose jobs are all completed and cached.
	Runs map[string]bool `json:"runs"`
	// Prior is last month's Runs, whose attempts cannot bill this month.
	Prior map[string]bool `json:"prior,omitempty"`
	// Carried holds jobs of last month's runs that finished this month. Only
	// hosted-first routes count them.
	Carried map[string]jobRecord `json:"carried,omitempty"`
	// Failed holds hosted-first jobs that finished without a runner, so a run
	// read once is still reported after a failed check or a restart.
	Failed map[string]HostedJob `json:"failed,omitempty"`
}

type jobRecord struct {
	Labels  []string `json:"l,omitempty"`
	Minutes float64  `json:"m"`
	// GitHub marks minutes billed to GitHub's allowance.
	GitHub bool `json:"g,omitempty"`
	// Unpriced marks a GitHub-hosted private job whose cost GitHub's Linux
	// minutes do not describe, which hosted-first routes cannot account.
	Unpriced bool `json:"u,omitempty"`
}

// Cache holds a collector's job cache in memory, for a check that must write no
// file. StatePath seeds it and is never saved.
type Cache struct{ raw []byte }

func (c *Collector) loadState(month string) (*state, error) {
	if c.Cache != nil && c.Cache.raw != nil {
		return decodeState(c.Cache.raw, month), nil
	}
	return loadState(c.StatePath, month)
}

func (c *Collector) saveState(s *state) error {
	if c.Cache == nil {
		return s.save(c.StatePath)
	}
	raw, err := json.Marshal(s)
	if err == nil {
		c.Cache.raw = raw
	}
	return err
}

// loadState returns the cache for month; a missing, other-month or unreadable
// cache starts empty, since every entry can be fetched again. The month before
// leaves only the run attempts it finished and its recent hosted failures.
func loadState(path, month string) (*state, error) {
	fresh := &state{PricingVersion: 1, Month: month, Jobs: map[string]jobRecord{}, Runs: map[string]bool{}}
	if path == "" {
		return fresh, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fresh, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeState(raw, month), nil
}

func decodeState(raw []byte, month string) *state {
	fresh := &state{PricingVersion: 1, Month: month, Jobs: map[string]jobRecord{}, Runs: map[string]bool{}}
	var s state
	if json.Unmarshal(raw, &s) != nil {
		return fresh
	}
	if s.Month != month {
		if start, err := time.Parse("2006-01", month); err == nil && s.Month == start.AddDate(0, -1, 0).Format("2006-01") {
			fresh.Prior, fresh.Failed = s.Runs, s.Failed
		}
		return fresh
	}
	if s.PricingVersion != fresh.PricingVersion {
		fresh.Failed = s.Failed
		return fresh
	}
	if s.Jobs == nil {
		s.Jobs = map[string]jobRecord{}
	}
	if s.Runs == nil {
		s.Runs = map[string]bool{}
	}
	return &s
}

func (s *state) save(path string) error {
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, raw)
}
