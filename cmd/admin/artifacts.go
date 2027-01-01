package admin

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/cli/exit"
	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/infra/httpapi"
)

// NewArtifactsCmd creates the artifacts subcommand: the files the daemon
// stores. Nothing here reaches a printer.
//
// Exit 0: done. Exit 1: the daemon refused the request, or a download failed.
// Exit 2: bad usage, or no daemon (or one without stored files).
func NewArtifactsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "artifacts",
		Short: "Store, list, download and delete files on the daemon",
		Long: "The files the daemon stores: models, G-code, timelapses and snapshots. Storing a file sends nothing to the\n" +
			"printer and starts nothing.",
		Args: exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(newArtifactsListCmd(), newArtifactsGetCmd(), newArtifactsUploadCmd(), newArtifactsDeleteCmd(),
		newArtifactsDownloadCmd(), newArtifactsLinkCmd())
	return cmd
}

// uploadKinds are the words of --kind.
var uploadKinds = map[string]replicatorv1.ArtifactKind{
	"stl":       replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_STL,
	"3mf":       replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_3MF,
	"step":      replicatorv1.ArtifactKind_ARTIFACT_KIND_MODEL_STEP,
	"gcode":     replicatorv1.ArtifactKind_ARTIFACT_KIND_GCODE,
	"timelapse": replicatorv1.ArtifactKind_ARTIFACT_KIND_TIMELAPSE,
	"snapshot":  replicatorv1.ArtifactKind_ARTIFACT_KIND_SNAPSHOT,
}

func kindWord(k replicatorv1.ArtifactKind) string {
	for word, v := range uploadKinds {
		if v == k {
			return word
		}
	}
	return "unknown"
}

// oneArg wants exactly one argument, which is what.
func oneArg(what string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != 1 || args[0] == "" {
			return exit.Usagef("want one argument: %s", what)
		}
		return nil
	}
}

// interruptible is the command's context, which an interrupt ends.
func interruptible(cmd *cobra.Command) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
}

// pageFlags adds the flags of a list that comes in pages.
func pageFlags(cmd *cobra.Command, size *int32, token *string) {
	cmd.Flags().Int32Var(size, "page-size", 0, "entries on a page (0: the daemon's default)")
	cmd.Flags().StringVar(token, "page-token", "", "the page to show, as the page before it says")
}

// checkPageSize refuses a page size that no daemon takes.
func checkPageSize(size int32) error {
	if size < 0 {
		return exit.Usagef("--page-size %d: want 0 or more", size)
	}
	return nil
}

func printNextPage(w io.Writer, token string) {
	if token != "" {
		_, _ = fmt.Fprintf(w, "next page: --page-token %s\n", token)
	}
}

// printProto prints m as the JSON of its contract. A field that is absent, and
// not merely zero, is left out.
func printProto(w io.Writer, m proto.Message) error {
	b, err := protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}.Marshal(m)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	// protojson varies its white space from build to build.
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return err
	}
	out.WriteByte('\n')
	_, err = out.WriteTo(w)
	return err
}

func newArtifactsListCmd() *cobra.Command {
	var (
		asJSON bool
		in     replicatorv1.ListArtifactsRequest
	)
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the stored files, newest first",
		Args:  exit.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkPageSize(in.GetPageSize()); err != nil {
				return err
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			page, err := c.ListArtifacts(ctx, &in)
			if err != nil {
				return artifactFailure(cmd, c, err)
			}
			if asJSON {
				return printProto(cmd.OutOrStdout(), page)
			}
			printArtifacts(cmd.OutOrStdout(), page)
			return nil
		},
	}
	urlFlag(cmd)
	pageFlags(cmd, &in.PageSize, &in.PageToken)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func printArtifacts(w io.Writer, page *replicatorv1.ListArtifactsResponse) {
	if len(page.GetArtifacts()) == 0 {
		_, _ = fmt.Fprintln(w, "no stored files")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		_, _ = fmt.Fprintln(tw, "ID\tKIND\tSIZE\tPRINTER\tCREATED\tFILE")
		for _, a := range page.GetArtifacts() {
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", a.GetArtifactId(), kindWord(a.GetKind()), byteSize(a.GetSizeBytes()),
				orDash(a.GetPrinterId()), a.GetCreatedAt().AsTime().Local().Format("2006-01-02 15:04"), a.GetFilename())
		}
		_ = tw.Flush()
	}
	printNextPage(w, page.GetNextPageToken())
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func newArtifactsGetCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "get <artifact_id>",
		Short: "Show what is known of one stored file",
		Args:  oneArg("the artifact's ID"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			got, err := c.GetArtifact(ctx, args[0])
			if err != nil {
				return artifactFailure(cmd, c, err)
			}
			if asJSON {
				return printProto(cmd.OutOrStdout(), got)
			}
			printArtifact(cmd.OutOrStdout(), got.GetArtifact())
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func printArtifact(w io.Writer, a *replicatorv1.Artifact) {
	for _, row := range [][2]string{
		{"id", a.GetArtifactId()},
		{"file", a.GetFilename()},
		{"kind", kindWord(a.GetKind())},
		{"type", a.GetContentType()},
		{"size", fmt.Sprintf("%s (%d bytes)", byteSize(a.GetSizeBytes()), a.GetSizeBytes())},
		{"sha256", a.GetSha256()},
		{"version", a.GetVersion()},
		{"printer", orDash(a.GetPrinterId())},
		{"created", a.GetCreatedAt().AsTime().Local().Format(time.RFC3339)},
		{"by", orDash(a.GetCreatedBy())},
	} {
		_, _ = fmt.Fprintf(w, "%-8s %s\n", row[0], row[1])
	}
}

func newArtifactsUploadCmd() *cobra.Command {
	var (
		kind, name string
		asJSON     bool
	)
	cmd := &cobra.Command{
		Use:   "upload <file> --kind <stl|3mf|step|gcode|timelapse|snapshot>",
		Short: "Store a file on the daemon",
		Args:  oneArg("the file"),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, ok := uploadKinds[kind]
			if !ok {
				return exit.Usagef("--kind %q: want stl, 3mf, step, gcode, timelapse or snapshot", kind)
			}
			printer, _ := cmd.Flags().GetString("printer")
			if printer == "" && cmd.Flags().Changed("printer") {
				return exit.Usagef("--printer is empty: leave it out for a file of no printer")
			}
			if !cmd.Flags().Changed("name") {
				name = filepath.Base(args[0])
			}
			f, err := os.Open(args[0])
			if err != nil {
				return exit.Usagef("%v", err)
			}
			defer func() { _ = f.Close() }()
			if fi, err := f.Stat(); err != nil || fi.IsDir() {
				return exit.Usagef("%s is not a file", args[0])
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			got, err := c.UploadArtifact(ctx, k, printer, name, f)
			if err != nil {
				return artifactFailure(cmd, c, err)
			}
			if asJSON {
				return printProto(cmd.OutOrStdout(), got)
			}
			printArtifact(cmd.OutOrStdout(), got.GetArtifact())
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().StringVar(&kind, "kind", "", "what the file is: stl, 3mf, step, gcode, timelapse or snapshot (required)")
	cmd.Flags().String("printer", "", "ID of the printer (prt_...) the file belongs to (default: none)")
	cmd.Flags().StringVar(&name, "name", "", "the name to store it under (default: the file's own)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newArtifactsDeleteCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "delete <artifact_id>",
		Short: "Delete one stored file",
		Args:  oneArg("the artifact's ID"),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			if err := c.DeleteArtifact(ctx, args[0]); err != nil {
				return artifactFailure(cmd, c, err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "deleted  %s\n", args[0])
			return nil
		},
	}
	urlFlag(cmd)
	return cmd
}

func newArtifactsLinkCmd() *cobra.Command {
	var (
		disposition string
		asJSON      bool
	)
	cmd := &cobra.Command{
		Use:   "link <artifact_id>",
		Short: "Print a signed link that downloads one stored file",
		Long: "Prints a signed link to one stored file. The link is a secret: whoever has it can download the file until it\n" +
			"expires, without a token.",
		Args: oneArg("the artifact's ID"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if d := domain.Disposition(disposition); d != domain.Attachment && d != domain.Inline {
				return exit.Usagef("--disposition %q: want attachment or inline", disposition)
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			link, err := c.CreateDownloadLink(ctx, &replicatorv1.CreateDownloadLinkRequest{ArtifactId: args[0], Disposition: &disposition})
			if err != nil {
				return artifactFailure(cmd, c, err)
			}
			if asJSON {
				return printProto(cmd.OutOrStdout(), link)
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), link.GetUrl())
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().StringVar(&disposition, "disposition", string(domain.Attachment), "attachment, to save the file, or inline, to show it (JPEG, PNG and MP4 only)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON, with the time the link expires")
	return cmd
}

func newArtifactsDownloadCmd() *cobra.Command {
	var out string
	cmd := &cobra.Command{
		Use:   "download <artifact_id> [-o <path>]",
		Short: "Download one stored file and check its SHA-256",
		Long: "Downloads one stored file to the path of -o, or to stdout without it (or with -o -). The file appears at the path\n" +
			"only once its SHA-256 is right, and replaces one that is there. On stdout the bytes are out before they can be\n" +
			"checked: exit 1 means that they are not good.",
		Args: oneArg("the artifact's ID"),
		RunE: func(cmd *cobra.Command, args []string) error {
			toFile := cmd.Flags().Changed("output") && out != "-"
			if toFile {
				if out == "" {
					return exit.Usagef("--output is empty: want a path")
				}
				// A rename would replace a device or a pipe.
				if fi, err := os.Stat(out); err == nil && !fi.Mode().IsRegular() {
					return exit.Usagef("--output %s is there and is not a file", out)
				}
			}
			ctx, stop := interruptible(cmd)
			defer stop()
			c := daemon(cmd)
			attachment := string(domain.Attachment)
			link, err := c.CreateDownloadLink(ctx, &replicatorv1.CreateDownloadLinkRequest{ArtifactId: args[0], Disposition: &attachment})
			if err != nil {
				return artifactFailure(cmd, c, err)
			}
			if !toFile {
				if err := downloadChecked(ctx, c, link, cmd.OutOrStdout()); err != nil {
					return artifactFailure(cmd, c, err)
				}
				return nil
			}
			if err := downloadFile(ctx, c, link, out); err != nil {
				return artifactFailure(cmd, c, err)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "saved    %s (%s)\n", out, byteSize(link.GetSizeBytes()))
			return nil
		},
	}
	urlFlag(cmd)
	cmd.Flags().StringVarP(&out, "output", "o", "", "the file to write (default: stdout)")
	return cmd
}

// errMismatch: the storage sent other bytes than the daemon signed for.
var errMismatch = errors.New("the downloaded bytes are not those of the stored file (size or SHA-256 differ)")

// checkedWriter digests what it passes on, and takes no more than left bytes.
type checkedWriter struct {
	w    io.Writer
	sum  hash.Hash
	left int64
}

func (c *checkedWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, errMismatch
	}
	n, err := c.w.Write(p)
	c.sum.Write(p[:n])
	c.left -= int64(n)
	return n, err
}

// downloadChecked writes the file of link to w, and fails with errMismatch if
// it was not the one the link is for.
func downloadChecked(ctx context.Context, c *httpapi.Client, link *replicatorv1.DownloadLinkResponse, w io.Writer) error {
	cw := &checkedWriter{w: w, sum: sha256.New(), left: link.GetSizeBytes()}
	if err := c.DownloadArtifact(ctx, link.GetUrl(), cw); err != nil {
		return err
	}
	if cw.left != 0 || hex.EncodeToString(cw.sum.Sum(nil)) != link.GetSha256() {
		return errMismatch
	}
	return nil
}

// downloadFile saves the file of link at path. The bytes go to a hidden file
// beside it, of this download alone, which is renamed once they are checked.
func downloadFile(ctx context.Context, c *httpapi.Client, link *replicatorv1.DownloadLinkResponse, path string) error {
	part := filepath.Join(filepath.Dir(path), ".replicator-"+rand.Text()+".part")
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	err = downloadChecked(ctx, c, link, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(part, path)
	}
	if err != nil {
		_ = os.Remove(part)
	}
	return err
}

// artifactFailure reports an error of the commands about the stored files and
// returns the exit code: Usage for bad input or no daemon with stored files,
// Failure for anything else.
func artifactFailure(cmd *cobra.Command, c *httpapi.Client, err error) error {
	return requestFailure(cmd, c, "stored files", err)
}

// requestFailure is artifactFailure for a daemon that may not have what.
func requestFailure(cmd *cobra.Command, c *httpapi.Client, what string, err error) error {
	say := func(code int, format string, args ...any) error {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), fmt.Sprintf(format, args...))
		return exit.Code(code)
	}
	var ae *httpapi.APIError
	switch {
	case errors.As(err, &ae) && ae.Status == http.StatusNotFound && ae.Kind == "":
		return say(exit.Usage, "the replicator daemon at %s has no %s (an older build?)", c.BaseURL(), what)
	case errors.As(err, &ae):
		return say(exit.Failure, "%s", ae.Public())
	case errors.Is(err, domain.ErrInvalidInput), errors.Is(err, domain.ErrBadRequest):
		return say(exit.Usage, "%s", domain.PublicMessage(err))
	case errors.Is(err, httpapi.ErrUnreachable):
		reportUnreachable(cmd.ErrOrStderr(), cmd, c, err)
		return exit.Code(exit.Usage)
	}
	return say(exit.Failure, "%v", err)
}
