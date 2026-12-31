package main

import (
	"context"
	"errors"
	"io"

	dynamic "github.com/morhaf-ko/zerobill/internal/controller"
)

// Tests point this at local fixtures. No flag, file or environment sets it.
var controllerOptions dynamic.Options

const controllerUsage = "usage: zerobill controller init|run CONFIG; see docs/controller.md"

// controllerCommand is separate from run: it reads only its own config and
// writes no GitHub variable.
func controllerCommand(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 2 || args[0] != "init" && args[0] != "run" {
		return errors.New(controllerUsage)
	}
	c, err := dynamic.Load(args[1])
	if err != nil {
		return err
	}
	if args[0] == "init" {
		return c.Init()
	}
	return c.Run(ctx, out, controllerOptions)
}
