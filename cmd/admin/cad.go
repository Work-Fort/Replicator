// SPDX-License-Identifier: Apache-2.0

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/config"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
	"github.com/Work-Fort/Replicator/internal/infra/mtls"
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
		Long: "The live CAD designs of the daemon. Only an agent can start and change one, with its own signed token or its own\n" +
			"client certificate. The same is there for agents as an MCP server at " + httpapi.CADMCPPath + ".\n\n" +
			"With a token, `start --channel` shows the design in the channel, and `end` ends it there.\n\n" +
			"With a certificate, --url is the daemon's listener for agents, and the agent does in Chat itself what is done there:\n" +
			"`start` without a channel, start a live design in Chat with the preview_ref of the answer and the kind cad_live,\n" +
			"and `bind` the design to it. Then send the steps. At the end, end both.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	start := &replicatorv1.StartCADDesignRequest{}
	startCmd := cadCmd("start", "Start an empty live design in a channel", exit.NoArgs, func(ctx context.Context, c *httpapi.Client, _ []string) (any, error) {
		return c.StartCAD(ctx, start)
	})
	startCmd.Flags().StringVar(&start.Channel, "channel", "", "name of the channel; leave it out with a client certificate, and bind the design")
	startCmd.Flags().StringVar(&start.Title, "title", "", "title of the design")
	_ = startCmd.MarkFlagRequired("title")

	bind := &replicatorv1.BindCADDesignRequest{}
	bindCmd := cadCmd("bind <design_id>", "Connect your design to the live design that you started in Chat", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
		return c.BindCAD(ctx, args[0], bind)
	})
	bindCmd.Flags().StringVar(&bind.LiveDesignId, "live-design", "", "ID of the live design in Chat")
	bindCmd.Flags().StringVar(&bind.ChannelId, "channel-id", "", "UUID of its channel, not the name")
	_ = bindCmd.MarkFlagRequired("live-design")
	_ = bindCmd.MarkFlagRequired("channel-id")

	step := &replicatorv1.CADStepRequest{}
	stepCmd := cadCmd("step <design_id> <operation> [<arguments>]", "Do one step, with its arguments as a JSON object", func(_ *cobra.Command, args []string) error {
		if len(args) < 2 || len(args) > 3 || args[0] == "" {
			return exit.Usagef("want the design's ID, the operation and its arguments as a JSON object")
		}
		step.Args = &structpb.Struct{}
		if len(args) == 3 && protojson.Unmarshal([]byte(args[2]), step.Args) != nil {
			return exit.Usagef("the arguments are not a JSON object")
		}
		return nil
	}, func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
		step.Op = args[1]
		return c.StepCAD(ctx, args[0], step)
	})
	stepCmd.Flags().Int64Var(&step.Generation, "generation", 0, "generation of the start or the claim")
	stepCmd.Flags().Int64Var(&step.Step, "step", 0, "number of the step: one more than the last")
	_ = stepCmd.MarkFlagRequired("generation")
	_ = stepCmd.MarkFlagRequired("step")

	cmd.AddCommand(startCmd, bindCmd, stepCmd,
		cadCmd("status <design_id>", "Show a live design", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
			return c.GetCAD(ctx, args[0])
		}),
		cadCmd("document <design_id>", "Print the design in the editor's format", oneArg(designArg), func(ctx context.Context, c *httpapi.Client, args []string) (any, error) {
			d, err := c.GetCADDocument(ctx, args[0])
			if err != nil {
				return nil, err
			}
			return json.RawMessage(d.GetText()), nil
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
			c, err := cadDaemon(cmd)
			if err != nil {
				return err
			}
			out, err := run(ctx, c, args)
			if err != nil {
				var ae *httpapi.APIError
				if errors.As(err, &ae) && ae.Status == http.StatusConflict && ae.Kind != "" {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s (%s)\n", cmd.CommandPath(), ae.Public(), ae.Kind)
					return exit.Code(exit.Failure)
				}
				return requestFailure(cmd, c, "live CAD designs", err)
			}
			switch out := out.(type) {
			case nil:
			case proto.Message:
				return printProto(cmd.OutOrStdout(), out)
			default:
				printJSON(cmd.OutOrStdout(), out)
			}
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().String("ca-cert", "", "PEM file of an authority to trust beside the system's, for an https daemon")
	cmd.Flags().String("client-cert", "", "PEM file of your client certificate, for the daemon's listener for agents")
	cmd.Flags().String("client-key", "", "PEM file of its key")
	return cmd
}

// cadDaemon is daemon with the caller's client certificate, which an https daemon that
// asks for one is shown.
func cadDaemon(cmd *cobra.Command) (*httpapi.Client, error) {
	if !strings.HasPrefix(config.ClientURL(cmd.Flags()), "https://") {
		return daemon(cmd), nil
	}
	flag := func(name string) string { v, _ := cmd.Flags().GetString(name); return v }
	ca, cert, key, err := config.CADClientFiles(flag("ca-cert"), flag("client-cert"), flag("client-key"))
	if err != nil {
		return nil, exit.Usagef("%v", err)
	}
	t, err := mtls.Client(ca, cert, key)
	if err != nil {
		return nil, exit.Usagef("%v", err)
	}
	return httpapi.NewClient(config.ClientURL(cmd.Flags())).WithTLS(t).WithToken(config.ClientToken().Reveal()), nil
}
