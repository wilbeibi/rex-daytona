package main

import (
	"context"
	"fmt"

	"github.com/wilbeibi/rex-daytona/internal/daytona"
)

func (e *cliEnv) cmdTemplate(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: rex-daytona template <build|status> [flags]")
	}
	sub, subArgs := args[0], args[1:]
	switch sub {
	case "-h", "-help", "--help":
		fmt.Fprint(e.stdout, `Usage: rex-daytona template <build|status> [flags]

Subcommands:
  build   Build the rex-daytona-dev image that new sandboxes start from
  status  Show whether the image is built

Run "rex-daytona template <subcommand> --help" for the flags of a subcommand.
`)
		return nil
	case "build":
		fs := e.newFlagSet("template build", "")
		name := fs.String("name", daytona.DefaultTemplateName, "Template image name")
		region := fs.String("region", daytona.DefaultRegion, "Daytona region of the build; earth is billed at the lowest rate")
		channel := fs.String("channel", "stable", "Rex release channel")
		asJSON := fs.Bool("json", false, "Output JSON")
		if _, err := e.parse(fs, subArgs); err != nil {
			return err
		}
		a, cleanup, err := e.newApp(true, false)
		if err != nil {
			return err
		}
		defer cleanup()
		if !*asJSON {
			fmt.Fprintf(e.stdout, "Building template image %s (git, node 22, claude, codex, uv, rex)...\n", *name)
		}
		_, stopProgress := e.startProgress(*asJSON, "building template image "+*name)
		defer stopProgress()
		info, err := a.BuildTemplate(ctx, daytona.TemplateSpec{
			Name:       *name,
			Region:     *region,
			RexChannel: *channel,
		})
		if err != nil {
			return err
		}
		stopProgress()
		if *asJSON {
			return e.writeJSON(info)
		}
		fmt.Fprintf(e.stdout, "Template %s (%s) status=%s\n", info.Name, info.ID, info.Status)
		return nil

	case "status":
		fs := e.newFlagSet("template status", "")
		name := fs.String("name", daytona.DefaultTemplateName, "Template image name")
		asJSON := fs.Bool("json", false, "Output JSON")
		if _, err := e.parse(fs, subArgs); err != nil {
			return err
		}
		a, cleanup, err := e.newApp(true, false)
		if err != nil {
			return err
		}
		defer cleanup()
		info, err := a.TemplateStatus(ctx, *name)
		if err != nil {
			return err
		}
		if *asJSON {
			return e.writeJSON(info)
		}
		fmt.Fprintf(e.stdout, "Template %s (%s) status=%s region=%s\n", info.Name, info.ID, info.Status, info.Region)
		return nil

	default:
		return fmt.Errorf("unknown template subcommand %q (expected build or status)", sub)
	}
}
