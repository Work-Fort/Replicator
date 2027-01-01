// SPDX-License-Identifier: Apache-2.0

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

const designArg = "the design's ID"

// NewCADCmd creates the cad subcommand: the live CAD designs of an agent. Taking
// over and saving are only for a person who is signed in, never for a command with a
// token, so they are not here.
//
// Exit 0: done. Exit 1: the daemon refused the request, or failed. Exit 2: bad usage,
// or no daemon (or one without live designs).
func NewCADCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cad",
		Short: "Model a part step by step in a live design that a channel watches",
		Long: "The live CAD designs of the daemon. Only an agent with its own signed token can start and change one. The same is\n" +
			"there for agents as an MCP server at " + httpapi.CADMCPPath + ".",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	var start httpapi.CADStart
	startCmd := cadCmd("start", "Start an empty live design in a channel", exit.NoArgs, func(ctx context.Context, c *httpapi.Client, _ []string) (any, error) {
		return c.StartCAD(ctx, start)
	})
	startCmd.Flags().StringVar(&start.Channel, "channel", "", "name of the channel")
	startCmd.Flags().StringVar(&start.Title, "title", "", "title of the design")
	_ = startCmd.MarkFlagRequired("channel")
	_ = startCmd.MarkFlagRequired("title")

	var step httpapi.CADStep
	stepCmd := cadCmd("step <design_id> <operation> [<arguments>]", "Do one step, with its arguments as a JSON object", func(_ *cobra.Command, args []string) error {
		if len(args) < 2 || len(args) > 3 || args[0] == "" {
			return exit.Usagef("want the design's ID, the operation and its arguments as a JSON object")
		}
		if len(args) == 3 && !json.Valid([]byte(args[2])) {
			return exit.Usagef("the arguments are not JSON")
		}
		return nil
	}, func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
		step.Op, step.Args = args[1], json.RawMessage("{}")
		if len(args) == 3 {
			step.Args = json.RawMessage(args[2])
		}
		return c.StepCAD(ctx, args[0], step)
	})
	stepCmd.Flags().Int64Var(&step.Generation, "generation", 0, "generation of the start or the claim")
	stepCmd.Flags().Int64Var(&step.Step, "step", 0, "number of the step: one more than the last")
	_ = stepCmd.MarkFlagRequired("generation")
	_ = stepCmd.MarkFlagRequired("step")

	cmd.AddCommand(startCmd, stepCmd,
		cadCmd("status <design_id>", "Show a live design", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
			return c.GetCAD(ctx, args[0])
		}),
		cadCmd("document <design_id>", "Print the design in the editor's format", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
			d, err := c.GetCADDocument(ctx, args[0])
			if err != nil {
				return nil, err
			}
			return json.RawMessage(d.Text), nil
		}),
		cadCmd("claim <design_id>", "Become the only writer of your design again", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
			return c.ClaimCAD(ctx, args[0])
		}),
		cadCmd("end <design_id>", "End your design for good", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
			return nil, c.EndCAD(ctx, args[0])
		}),
	)
	return cmd
}

// cadCmd is a command that prints what run returns as JSON.
func cadCmd(use, short string, args cobra.PositionalArgs, run func(context.Context, *httpapi.Client, []string) (any, error)) *cobra.Command {
	cmd := &cobra.Command{
		Use: use, Short: short, Args: args,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			out, err := run(ctx, c, args)
			if err != nil {
				var ae *httpapi.APIError
				if errors.As(err, &ae) && ae.Status == http.StatusConflict && ae.Kind != "" {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s (%s)\n", cmd.CommandPath(), ae.Public(), ae.Kind)
					return exit.Code(exit.Failure)
				}
				return requestFailure(cmd, c, "live CAD designs", err)
			}
			if out != nil {
				printJSON(cmd.OutOrStdout(), out)
			}
			return nil
		},
	}
	urlFlag(cmd)
	return cmd
}
