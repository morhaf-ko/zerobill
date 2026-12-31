package hostagent

import (
	"errors"

	"github.com/morhaf-ko/zerobill/internal/linuxhost"
	"github.com/morhaf-ko/zerobill/internal/registration"
)

// Driver is what a checked config hands a guest driver. It holds each owner's
// GitHub credential, so it is never written or printed.
type Driver struct {
	// Guests lacks only how a listener is proven gone, which the driver picks.
	Guests       linuxhost.Config
	Registration registration.Config
	// The records Init wrote for the adapter and the registrar.
	Slots, Runners string
	Meter          linuxhost.Meter
	Run            linuxhost.Run
}

type guests struct {
	*linuxhost.Host
	registrar *registration.Registrar
}

// Close lets the adapter's background launches end before it releases the
// registrar they use.
func (g guests) Close() error {
	err := g.Host.Close()
	return errors.Join(err, g.registrar.Close())
}

// OpenGuests is the guest driver: the Linux adapter with the GitHub registrar as
// its authority. No listener fence ships, so the adapter always withdraws
// through the scale set SDK and never asks for the REST DELETE, which forces a
// removal. Opening contacts nothing and starts nothing.
//
// Serve uses it only for a config that sets start_guests. Setting that is the
// activation step, which needs the operator's approval; see docs/host-agent.md.
func OpenGuests(d Driver) (Guests, error) {
	r, err := registration.Open(d.Registration, d.Runners)
	if err != nil {
		return nil, err
	}
	d.Guests.Withdrawal = true
	h, err := linuxhost.Open(d.Guests, d.Slots, r, d.Meter, nil, d.Run)
	if err != nil {
		return nil, errors.Join(err, r.Close())
	}
	return guests{h, r}, nil
}
