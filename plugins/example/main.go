// Command example is the reference plugin bundled with Console. It is part of
// the AGPL core and only describes itself.
package main

import (
	"context"

	"github.com/beewii/console/pkg/pluginsdk"
)

type example struct{}

func (example) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{
		Name:        "example",
		Version:     "0.1.0",
		DisplayName: "Example",
		Description: "Reference plugin bundled with Console.",
	}, nil
}

func main() { pluginsdk.Serve(example{}) }
