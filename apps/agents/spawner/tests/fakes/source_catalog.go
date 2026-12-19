package fakes

import (
	"context"

	"github.com/defos-ai/commander/framework/agent/packages"
)

// SourceCatalog serves a fixed source list, or Err, and counts reads.
type SourceCatalog struct {
	List  packages.Sources
	Err   error
	Reads *int
}

func (c SourceCatalog) Sources(context.Context) (packages.Sources, error) {
	if c.Reads != nil {
		*c.Reads++
	}
	return c.List, c.Err
}
