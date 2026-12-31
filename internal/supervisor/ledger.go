package supervisor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
)

const ledgerVersion = 1

// ledger is the host's durable account of commitments and authority. Every
// commitment is written here before the host is asked to act on it.
type ledger struct {
	Version  int
	Boot     string
	Next     uint64 // guest names are never reused
	Guests   []*Guest
	Writers  map[int64]writer
	Holders  []string
	DrainSeq uint64
	// Recovering and Ceiling keep pressure hysteresis across restarts.
	Recovering bool
	Ceiling    int
	LastOwner  int64
	Served     []string // attempts a guest was given
	// Tries counts, per attempt, the guests started that no job has used. It
	// holds at most maxTracked attempts for each owner.
	Tries map[string]int
	// Cutoff is when the last start, shutdown or drain was. Only a sample taken
	// after it proves a guest gone or the host empty. Calling marks a start or
	// shutdown not yet seen to return.
	Cutoff  time.Time `json:",omitzero"`
	Calling bool      `json:",omitzero"`
}

type writer struct {
	Name    string
	Seq     uint64
	Expires time.Time
}

// Init writes an empty ledger. It refuses to overwrite one: a missing ledger is
// an explicit operator step, never something Open repairs.
func Init(path string) error {
	raw, err := json.Marshal(ledger{Version: ledgerVersion})
	if err != nil {
		return err
	}
	return atomicfile.Create(path, raw)
}

func loadLedger(path string) (ledger, error) {
	var l ledger
	f, err := os.Open(path)
	if err != nil {
		return l, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(&l); err != nil {
		return l, fmt.Errorf("ledger %s: %w", path, err)
	}
	if l.Version != ledgerVersion {
		return l, fmt.Errorf("ledger %s: unsupported version %d", path, l.Version)
	}
	if l.Writers == nil {
		l.Writers = map[int64]writer{}
	}
	if l.Tries == nil {
		l.Tries = map[string]int{}
	}
	return l, nil
}

func (s *Supervisor) save() error {
	raw, err := json.Marshal(s.state)
	if err != nil || bytes.Equal(raw, s.saved) {
		return err
	}
	if err := atomicfile.Write(s.path, raw); err != nil {
		s.saved = nil // the rename may have landed, so the file could hold either
		return err
	}
	s.saved = raw
	return nil
}
