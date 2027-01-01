package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// The print queue (queue.proto). What only a person may do is not here: a
// challenge, a confirmation, a reconciliation and a resume need a session that
// this client, which has only a token, never is.

// queuePath is the path of what a printer or a job has under rest.
func queuePath(collection, what, id, rest string) (string, error) {
	// The dots would be another path; the others are escaped.
	if id == "" || id == "." || id == ".." {
		return "", domain.Invalidf("%q is not a %s ID", id, what)
	}
	return "/v1/" + collection + "/" + url.PathEscape(id) + rest, nil
}

func printerPath(id, rest string) (string, error) {
	return queuePath("printers", "printer", id, rest)
}

func jobPath(id, rest string) (string, error) { return queuePath("jobs", "job", id, rest) }

// post sends in once, and returns the status of an answer that is no error.
func (c *Client) post(ctx context.Context, path string, in, out proto.Message) (int, error) {
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(in)
	if err != nil {
		return 0, fmt.Errorf("daemon: encoding the request of %s: %w", path, err)
	}
	var into any
	if out != nil {
		into = out
	}
	return c.send(ctx, http.MethodPost, path, nil, json.RawMessage(body), into)
}

// checkJob refuses an answer without the job, which is always sent.
func checkJob(out *replicatorv1.PrintJobResponse, err error) (*replicatorv1.PrintJobResponse, error) {
	if err != nil {
		return nil, err
	}
	if out.GetJob().GetJobId() == "" {
		return nil, errors.New("daemon: the answer has no print job")
	}
	return out, nil
}

// ListJobs returns one page of the jobs of a printer: those in its queue, then
// those that ended.
func (c *Client) ListJobs(ctx context.Context, in *replicatorv1.ListJobsRequest) (*replicatorv1.ListJobsResponse, error) {
	path, err := printerPath(in.GetPrinterId(), "/jobs")
	if err != nil {
		return nil, err
	}
	out := &replicatorv1.ListJobsResponse{}
	if err := c.get(ctx, path, pageQuery(in.GetPageSize(), in.GetPageToken()), out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetJob returns one print job.
func (c *Client) GetJob(ctx context.Context, jobID string) (*replicatorv1.PrintJobResponse, error) {
	path, err := jobPath(jobID, "")
	if err != nil {
		return nil, err
	}
	out := &replicatorv1.PrintJobResponse{}
	return checkJob(out, c.get(ctx, path, nil, out))
}

// EnqueueJob adds a job at the end of a printer's queue. It starts nothing.
func (c *Client) EnqueueJob(ctx context.Context, in *replicatorv1.EnqueueJobRequest) (*replicatorv1.PrintJobResponse, error) {
	path, err := printerPath(in.GetPrinterId(), "/jobs")
	if err != nil {
		return nil, err
	}
	out := &replicatorv1.PrintJobResponse{}
	_, err = c.post(ctx, path, in, out)
	return checkJob(out, err)
}

// ReorderQueue puts the jobs that wait in a new order, and returns the first
// page of the list.
func (c *Client) ReorderQueue(ctx context.Context, in *replicatorv1.ReorderQueueRequest) (*replicatorv1.ListJobsResponse, error) {
	path, err := printerPath(in.GetPrinterId(), "/queue/reorder")
	if err != nil {
		return nil, err
	}
	out := &replicatorv1.ListJobsResponse{}
	if _, err := c.post(ctx, path, in, out); err != nil {
		return nil, err
	}
	return out, nil
}

// PauseJob asks the printer to pause a job. The job in the answer can still
// have the status from before: it changes when the printer reports it.
func (c *Client) PauseJob(ctx context.Context, jobID string) (*replicatorv1.PrintJobResponse, error) {
	return c.controlJob(ctx, jobID, "/pause")
}

// CancelJob cancels a job. For one that is running, see PauseJob.
func (c *Client) CancelJob(ctx context.Context, jobID string) (*replicatorv1.PrintJobResponse, error) {
	return c.controlJob(ctx, jobID, "/cancel")
}

func (c *Client) controlJob(ctx context.Context, jobID, action string) (*replicatorv1.PrintJobResponse, error) {
	path, err := jobPath(jobID, action)
	if err != nil {
		return nil, err
	}
	out := &replicatorv1.PrintJobResponse{}
	_, err = c.post(ctx, path, &replicatorv1.JobControlRequest{JobId: jobID}, out)
	return checkJob(out, err)
}

// EmergencyStop stops a printer. It asks once and never again, whatever the
// answer. Only without an error was the stop sent, and that is not yet a
// printer that stands still.
func (c *Client) EmergencyStop(ctx context.Context, printerID string) error {
	path, err := printerPath(printerID, "/emergency-stop")
	if err != nil {
		return err
	}
	status, err := c.post(ctx, path, &replicatorv1.EmergencyStopRequest{PrinterId: printerID}, nil)
	if err == nil && status != http.StatusNoContent {
		// Something else than the daemon's route answered.
		err = fmt.Errorf("daemon: the answer to the emergency stop is HTTP %d, not 204", status)
	}
	return err
}
