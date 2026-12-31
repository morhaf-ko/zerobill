package hostagent

import (
	"context"
	"net"
	"path/filepath"

	"github.com/morhaf-ko/zerobill/internal/controller"
	"github.com/morhaf-ko/zerobill/internal/linuxhost"
)

// InitControl writes the first state of one system unit's control and refuses to
// replace one.
func InitControl(unit, state string) error {
	if err := controlState(state); err != nil {
		return err
	}
	return linuxhost.InitControl(state, unit)
}

// ServeControl answers the one request on conn for unit and closes conn. It
// never writes a first state.
func ServeControl(ctx context.Context, p Platform, conn net.Conn, unit, state string) error {
	defer conn.Close()
	if err := controlState(state); err != nil {
		return err
	}
	r := p.readers()
	return linuxhost.ServeControl(ctx, conn, state, unit, r.Run, r.ReadFile)
}

// controlState requires a state file in a directory only this user can enter.
func controlState(path string) error {
	if err := controller.StatePath(path); err != nil {
		return err
	}
	return privateDir(filepath.Dir(path))
}
