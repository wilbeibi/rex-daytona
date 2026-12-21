package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
)

// Words for generated box names such as "brisk-otter". None is a command verb, and
// every pair is a valid host alias well under the 63-byte limit.
var (
	nameAdjectives = []string{
		"amber", "bold", "brisk", "calm", "clever", "cosmic", "crisp", "dapper",
		"eager", "fuzzy", "gentle", "glad", "golden", "happy", "jolly", "keen",
		"lucky", "mellow", "misty", "nimble", "noble", "plucky", "quiet", "rapid",
		"rosy", "rustic", "shiny", "silver", "snowy", "sunny", "swift", "witty",
	}
	nameNouns = []string{
		"badger", "beacon", "bison", "cedar", "comet", "coral", "crane", "falcon",
		"fern", "finch", "fox", "gecko", "harbor", "heron", "kiwi", "koala",
		"lark", "lotus", "maple", "meadow", "moose", "orca", "otter", "panda",
		"pebble", "puffin", "raven", "river", "robin", "summit", "tiger", "willow",
	}
)

func randomName() string {
	return nameAdjectives[rand.IntN(len(nameAdjectives))] + "-" + nameNouns[rand.IntN(len(nameNouns))]
}

// freeName returns a generated name that no live sandbox uses. Daytona does not keep
// names unique, and the ssh entry and Rex host are keyed by name.
func (a *App) freeName(ctx context.Context) (string, error) {
	for range 8 {
		name := randomName()
		var taken *NameTakenError
		if err := a.checkNameFree(ctx, name); err == nil {
			return name, nil
		} else if !errors.As(err, &taken) {
			return "", err
		}
	}
	return "", fmt.Errorf("could not pick an unused name; pass one, e.g. `rbox new dev1`")
}

// NameTakenError reports that a live sandbox already has the name. Managed says
// whether rbox made it, and so whether `rbox <name>` can go to it.
type NameTakenError struct {
	Name    string
	ID      string
	State   daytona.SandboxState
	Managed bool
}

func (e *NameTakenError) Error() string {
	if !e.Managed {
		return fmt.Sprintf("a sandbox named %q already exists and rbox did not make it; choose another name", e.Name)
	}
	return fmt.Sprintf("box %q already exists (%s); go to it with `rbox %s`, or choose another name", e.Name, e.State, e.Name)
}

// checkNameFree returns a *NameTakenError when a live sandbox has name.
func (a *App) checkNameFree(ctx context.Context, name string) error {
	existing, err := a.Provider.Resolve(ctx, name)
	switch {
	case errors.Is(err, daytona.ErrNotFound):
		return nil
	case err != nil:
		return err
	case existing.State.IsGone():
		// A deleted sandbox is still listed for some seconds; its name is free.
		return nil
	}
	return &NameTakenError{Name: name, ID: existing.ID, State: existing.State, Managed: existing.Managed()}
}
