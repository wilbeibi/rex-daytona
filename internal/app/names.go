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
		if err := a.checkNameFree(ctx, name); err == nil {
			return name, nil
		} else if !errors.Is(err, errNameTaken) {
			return "", err
		}
	}
	return "", fmt.Errorf("could not pick an unused name; pass one, e.g. `rbox new dev1`")
}

var errNameTaken = errors.New("name taken")

// checkNameFree returns an error wrapping errNameTaken when a live sandbox has name.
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
	return fmt.Errorf("%w: a box named %q already exists (%s); connect with `rbox %s` or choose another name",
		errNameTaken, name, existing.ID, name)
}
