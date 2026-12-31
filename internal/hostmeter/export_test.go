package hostmeter

// DisownPID lets a test keep the watchdog in its own process, where it shares
// the fake clock: the meter refuses a heartbeat that carries its own process ID.
func (m *Meter) DisownPID() { m.pid++ }
