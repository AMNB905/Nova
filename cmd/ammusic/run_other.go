//go:build !windows

package main

import (
	"context"
	"os"
)

func run(ctx context.Context, o options, _ *os.File) error {
	cfg, err := o.load("config.json")
	if err != nil {
		return err
	}
	return serve(ctx, cfg, nil)
}
