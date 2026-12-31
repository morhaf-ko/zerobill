package hostmeter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/morhaf-ko/zerobill/internal/atomicfile"
	"github.com/morhaf-ko/zerobill/internal/supervisor"
)

// The watchdog's evidence is a heartbeat file and the lock beside it. A beat
// counts only while its writer still holds the lock, names this boot, is recent
// and comes from another process than the meter's.

const (
	watchdogGap = "watchdog"
	maxBeat     = 1 << 10
)

type beat struct {
	Boot string    `json:"boot"`
	At   time.Time `json:"at"`
	PID  int       `json:"pid"`
}

// Watchdog writes the heartbeat. Run it in a process of its own, so that it
// stops being proven when that process dies or hangs, whatever the supervisor's
// process does. zerobill host watchdog runs one.
type Watchdog struct {
	path string
	os   string
	r    Readers
	pid  int
	lock *os.File
}

// OpenWatchdog takes the heartbeat at path for this process. It needs
// Readers.Now, and Run on darwin or ReadFile on linux.
func OpenWatchdog(path, goos string, r Readers) (*Watchdog, error) {
	if r.Now == nil || goos == "linux" && r.ReadFile == nil || goos == "darwin" && r.Run == nil || goos != "linux" && goos != "darwin" {
		return nil, errors.New("hostmeter: watchdog needs linux or darwin, its reader and a clock")
	}
	lock, err := atomicfile.Lock(path)
	if err != nil {
		return nil, err
	}
	return &Watchdog{path: path, os: goos, r: r, pid: os.Getpid(), lock: lock}, nil
}

// Beat writes one heartbeat. Call it every five seconds.
func (w *Watchdog) Beat(ctx context.Context) error {
	if w.lock == nil {
		return os.ErrClosed
	}
	boot, err := w.boot(ctx)
	if err != nil {
		return fmt.Errorf("hostmeter: boot identity: %w", err)
	}
	raw, err := json.Marshal(beat{Boot: boot, At: w.r.Now().Round(0), PID: w.pid})
	if err != nil {
		return err
	}
	return atomicfile.Write(w.path, raw)
}

func (w *Watchdog) boot(ctx context.Context) (string, error) {
	if w.os == "linux" {
		return linuxBoot(w.r)
	}
	v, err := sysctls(ctx, w.r, bootSession)
	if err != nil {
		return "", err
	}
	return v[0], nil
}

// Close gives the heartbeat up, after which it proves nothing.
func (w *Watchdog) Close() error {
	if w.lock == nil {
		return os.ErrClosed
	}
	lock := w.lock
	w.lock = nil
	return lock.Close()
}

// heartbeat returns the time of the watchdog's last proven beat.
func (m *Meter) heartbeat(boot string) (time.Time, error) {
	var none time.Time
	lock, err := os.Open(m.cfg.Heartbeat + ".lock")
	if err != nil {
		return none, err
	}
	defer lock.Close()
	// A shared lock is refused only while the writer holds its exclusive one.
	switch err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); {
	case err == nil:
		return none, errors.New("no watchdog process holds the heartbeat")
	case !errors.Is(err, syscall.EWOULDBLOCK):
		return none, err
	}
	info, err := os.Lstat(m.cfg.Heartbeat)
	if err != nil {
		return none, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > maxBeat {
		return none, errors.New("heartbeat must be a small regular file only its owner can write")
	}
	raw, err := ReadFile(m.cfg.Heartbeat)
	if err != nil {
		return none, err
	}
	var b beat
	if err := json.Unmarshal(raw, &b); err != nil {
		return none, fmt.Errorf("heartbeat: %w", err)
	}
	switch age := m.now().Sub(b.At); {
	case b.Boot != boot:
		return none, errors.New("heartbeat is from another boot")
	case b.PID <= 0 || b.PID == m.pid:
		return none, errors.New("heartbeat is not from an independent process")
	case b.At.IsZero() || age >= fresh || age < -supervisor.ClockSkew:
		return none, errors.New("heartbeat is stale or ahead of the clock")
	}
	return b.At, nil
}
