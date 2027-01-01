package printer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Default timeouts for slow commands, used when ctx has no deadline.
// Elegoo's LAN web UI waits 60s for pause/stop, 180s for a timelapse export, 50s for homing, 25s for
// moves and 5 min for filament load/unload. Print lifecycle commands answer
// only after the mechanical sequence finishes (a resume reheats first), so
// they get 90s.
const (
	lifecycleTimeout = 90 * time.Second
	timelapseTimeout = 180 * time.Second
	homeTimeout      = 50 * time.Second
	moveTimeout      = 25 * time.Second
	filamentTimeout  = 5 * time.Minute
)

func (c *Client) callWithin(ctx context.Context, d time.Duration, m Method, params, result any) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d)
		defer cancel()
	}
	return c.Call(ctx, m, params, result)
}

// ---- status and attributes ----

// Attributes returns model, serial number, host name and firmware versions
// (method 1001).
func (c *Client) Attributes(ctx context.Context) (*domain.Attributes, error) {
	// Like the status, the fetched attributes go to the subscriber where
	// the response arrives, in order with the pushed ones (6008).
	var raw json.RawMessage
	emit := func(result json.RawMessage) {
		if a, err := decodeAttributes(result); err == nil {
			c.emitAttributes(a)
		}
	}
	if err := c.call(ctx, MethodGetSystemInfo, nil, &raw, emit); err != nil {
		return nil, err
	}
	a, err := decodeAttributes(raw)
	if err != nil {
		return nil, fmt.Errorf("replicator: decoding attributes: %w", err)
	}
	return a, nil
}

// Status fetches the full status (method 1002) and resets the push-merge
// cache to it.
//
// The response is applied where it arrives (see applyFullStatus), not here:
// by the time this goroutine runs again, pushes newer than the response may
// already have been merged and sent to the subscriber.
func (c *Client) Status(ctx context.Context) (*domain.Status, error) {
	f := c.status.begin()
	defer c.status.end(f)
	apply := func(raw json.RawMessage) { c.applyFullStatus(f, raw) }
	var raw json.RawMessage
	if err := c.call(ctx, MethodGetBasicInfo, nil, &raw, apply); err != nil {
		return nil, err
	}
	return DecodeStatus(raw)
}

// applyFullStatus resets the push-merge cache to the result of f (see
// statusCache.setFull) and sends it to the subscriber. It runs on the delivery
// goroutine, so the full status and the pushes are applied and emitted in the
// order they arrived.
func (c *Client) applyFullStatus(f *statusFetch, raw json.RawMessage) {
	if err := c.status.setFull(f, raw, c.emitStatus); err != nil {
		c.log.Warn("replicator: decoding status", "err", err)
	}
}

// LatestStatus returns the most recent merged status without a round trip,
// or nil if no full status has been received on the current connection.
func (c *Client) LatestStatus(_ context.Context) *domain.Status {
	raw := c.status.snapshot()
	if raw == nil {
		return nil
	}
	s, err := DecodeStatus(raw)
	if err != nil {
		return nil
	}
	return s
}

// CanvasStatus returns the Canvas state: Spools, active Spool and auto-refill
// (method 2005).
func (c *Client) CanvasStatus(ctx context.Context) (*domain.CanvasInfo, error) {
	var r struct {
		CanvasInfo *wireCanvasInfo `json:"canvas_info"`
	}
	if err := c.Call(ctx, MethodGetCanvasInfo, nil, &r); err != nil {
		return nil, err
	}
	if r.CanvasInfo == nil {
		return nil, errors.New("replicator: canvas status: no canvas_info in response")
	}
	ci := r.CanvasInfo.toDomain()
	return &ci, nil
}

// LiveVideoURL returns the camera stream URL (method 1042).
func (c *Client) LiveVideoURL(ctx context.Context) (string, error) {
	var r struct {
		URL string `json:"url"`
	}
	if err := c.Call(ctx, MethodGetLivingVideoURL, nil, &r); err != nil {
		return "", err
	}
	if r.URL == "" {
		return "", errors.New("replicator: printer returned an empty video URL")
	}
	return r.URL, nil
}

// ---- printing ----

// StartPrint starts printing a file already on the printer (method 1020).
// For u-disk files a leading "/" is added if missing, as Elegoo's web UI does.
func (c *Client) StartPrint(ctx context.Context, p domain.StartPrintParams) error {
	if p.Filename == "" {
		return errors.New("replicator: start print: filename is required")
	}
	if p.Storage == "" {
		p.Storage = domain.StorageLocal
	}
	if p.Storage == domain.StorageUDisk && !strings.HasPrefix(p.Filename, "/") {
		p.Filename = "/" + p.Filename
	}
	if p.Config.PrintLayout == "" {
		p.Config.PrintLayout = domain.PlateTextured
	}
	// Without a slot map the start is single-material: slot_map is left out
	// (startPrintParamsToWire).
	return c.callWithin(ctx, lifecycleTimeout, MethodStartPrint, startPrintParamsToWire(p), nil)
}

// PausePrint pauses the current print (method 1021).
func (c *Client) PausePrint(ctx context.Context) error {
	return c.callWithin(ctx, lifecycleTimeout, MethodPausePrint, nil, nil)
}

// ResumePrint resumes a paused print (method 1023).
func (c *Client) ResumePrint(ctx context.Context) error {
	return c.callWithin(ctx, lifecycleTimeout, MethodResumePrint, nil, nil)
}

// StopPrint cancels the current print (method 1022).
func (c *Client) StopPrint(ctx context.Context) error {
	return c.callWithin(ctx, lifecycleTimeout, MethodCancelPrint, nil, nil)
}

// EmergencyStop halts the printer immediately (method 1007, "UrgentStop").
func (c *Client) EmergencyStop(ctx context.Context) error {
	return c.Call(ctx, MethodUrgentStop, nil, nil)
}

// ---- controls ----

// SetTemperature sets nozzle and/or bed targets (method 1028). elegoo-link
// advertises extruder 0-300 °C and bed 0-120 °C.
func (c *Client) SetTemperature(ctx context.Context, p domain.TemperatureParams) error {
	if p.Extruder == nil && p.HeaterBed == nil {
		return errors.New("replicator: set temperature: no target given")
	}
	if p.Extruder != nil && (*p.Extruder < 0 || *p.Extruder > 300) {
		return fmt.Errorf("replicator: extruder target %g outside 0-300", *p.Extruder)
	}
	if p.HeaterBed != nil && (*p.HeaterBed < 0 || *p.HeaterBed > 120) {
		return fmt.Errorf("replicator: bed target %g outside 0-120", *p.HeaterBed)
	}
	return c.Call(ctx, MethodTemperatureControl, temperatureParamsToWire(p), nil)
}

// SetFans sets fan speeds (method 1030).
func (c *Client) SetFans(ctx context.Context, p domain.FanParams) error {
	n := 0
	for _, v := range []*int{p.Fan, p.BoxFan, p.AuxFan} {
		if v != nil {
			n++
			if *v < 0 || *v > 100 {
				return fmt.Errorf("replicator: fan speed %d outside 0-100", *v)
			}
		}
	}
	if n == 0 {
		return errors.New("replicator: set fans: no fan given")
	}
	return c.Call(ctx, MethodFanControl, fanParamsToWire(p), nil)
}

// SetLight switches the chamber light (method 1029, {"power":0|1}).
func (c *Client) SetLight(ctx context.Context, on bool) error {
	power := 0
	if on {
		power = 1
	}
	return c.Call(ctx, MethodLightSwitch, map[string]int{"power": power}, nil)
}

// SetSpeedMode sets the print speed preset (method 1031).
func (c *Client) SetSpeedMode(ctx context.Context, mode domain.SpeedMode) error {
	if mode < domain.SpeedSilent || mode > domain.SpeedLudicrous {
		return fmt.Errorf("replicator: invalid speed mode %d", mode)
	}
	return c.Call(ctx, MethodPrintSpeedControl, map[string]domain.SpeedMode{"mode": mode}, nil)
}

// HomeAxes homes the given axes, e.g. "xyz" or "z" (method 1026).
func (c *Client) HomeAxes(ctx context.Context, axes string) error {
	if axes == "" {
		return errors.New("replicator: home: no axes given")
	}
	return c.callWithin(ctx, homeTimeout, MethodXYZHomeControl,
		map[string]string{"homed_axes": strings.ToLower(axes)}, nil)
}

// MoveAxis jogs one axis ("x", "y" or "z") by distance mm (method 1027).
func (c *Client) MoveAxis(ctx context.Context, axis string, distance float64) error {
	if axis == "" {
		return errors.New("replicator: move: no axis given")
	}
	return c.callWithin(ctx, moveTimeout, MethodXYZMoveControl, struct {
		Axes     string  `json:"axes"`
		Distance float64 `json:"distance"`
	}{strings.ToLower(axis), distance}, nil)
}

// SetPrinterName renames the printer (method 1043).
func (c *Client) SetPrinterName(ctx context.Context, name string) error {
	return c.Call(ctx, MethodSetDeviceName, map[string]string{"hostname": name}, nil)
}

// ---- filament ----

// SetAutoRefill toggles Canvas auto-refill (method 2004).
func (c *Client) SetAutoRefill(ctx context.Context, enable bool) error {
	return c.Call(ctx, MethodSetAutoRefill, map[string]bool{"auto_refill": enable}, nil)
}

type canvasTray struct {
	CanvasID int `json:"canvas_id"`
	TrayID   int `json:"tray_id"`
}

// LoadFilament loads filament from a Canvas Spool (method 2001).
// trayID is 0-based: 0 is Spool 1.
func (c *Client) LoadFilament(ctx context.Context, canvasID, trayID int) error {
	return c.callWithin(ctx, filamentTimeout, MethodLoadFilament, canvasTray{canvasID, trayID}, nil)
}

// UnloadFilament unloads filament back to a Canvas Spool (method 2002).
func (c *Client) UnloadFilament(ctx context.Context, canvasID, trayID int) error {
	return c.callWithin(ctx, filamentTimeout, MethodUnloadFilament, canvasTray{canvasID, trayID}, nil)
}

// FilamentInfo describes the filament on a Canvas Spool (method 2003).
// Note the min/max field names differ from the ones status reports.
type FilamentInfo struct {
	CanvasID        int    `json:"canvas_id"`
	TrayID          int    `json:"tray_id"` // 0-based: 0 is Spool 1
	Brand           string `json:"brand"`
	FilamentType    string `json:"filament_type"`
	FilamentName    string `json:"filament_name"`
	FilamentCode    string `json:"filament_code"`  // e.g. "0x0000" for PLA
	FilamentColor   string `json:"filament_color"` // e.g. "#FFFFFF"
	FilamentMinTemp int    `json:"filament_min_temp"`
	FilamentMaxTemp int    `json:"filament_max_temp"`
}

// SetFilamentInfo sets the filament metadata of a Canvas Spool (method 2003).
func (c *Client) SetFilamentInfo(ctx context.Context, f FilamentInfo) error {
	return c.Call(ctx, MethodSetFilamentInfo, f, nil)
}

// Feed loads filament on the direct extruder without Canvas (method 1024).
func (c *Client) Feed(ctx context.Context) error {
	return c.callWithin(ctx, filamentTimeout, MethodFeed, nil, nil)
}

// Retreat unloads filament from the direct extruder (method 1025).
func (c *Client) Retreat(ctx context.Context) error {
	return c.callWithin(ctx, filamentTimeout, MethodRetreat, nil, nil)
}

// ---- calibration ----

// AutoLevel runs bed leveling (method 1032).
func (c *Client) AutoLevel(ctx context.Context) error {
	return c.Call(ctx, MethodAutoLeveling, nil, nil)
}

// VibrationOptimize runs the resonance test (method 1033).
func (c *Client) VibrationOptimize(ctx context.Context) error {
	return c.Call(ctx, MethodVibrationOptimize, nil, nil)
}

// PIDDetect runs PID calibration (method 1034).
func (c *Client) PIDDetect(ctx context.Context) error {
	return c.Call(ctx, MethodPIDDetect, nil, nil)
}

// SelfCheckParams selects the steps of the one-key self check (method 1035).
type SelfCheckParams struct {
	RingingOptimize bool `json:"ringing_optimize"`
	PIDCheck        bool `json:"pid_check"`
	AutoBedLeveling bool `json:"auto_bed_leveling"`
}

// SelfCheck runs the one-key self check (method 1035). Elegoo's web UI
// enables all three steps.
func (c *Client) SelfCheck(ctx context.Context, p SelfCheckParams) error {
	return c.Call(ctx, MethodOneKeyCheck, p, nil)
}

// ---- files ----

// ListFiles lists files (method 1044). Storage defaults to local and Limit
// to 50.
func (c *Client) ListFiles(ctx context.Context, p domain.FileListParams) (*domain.FileList, error) {
	if p.Storage == "" {
		p.Storage = domain.StorageLocal
	}
	if p.Limit == 0 {
		p.Limit = 50
	}
	var raw json.RawMessage
	if err := c.Call(ctx, MethodGetFileList, fileListParamsToWire(p), &raw); err != nil {
		return nil, err
	}
	fl, err := decodeFileList(raw)
	if err != nil {
		return nil, fmt.Errorf("replicator: decoding file list: %w", err)
	}
	return fl, nil
}

// FileThumbnail returns a file's thumbnail as the printer sends it (a
// base64 PNG; Elegoo's web UI prefixes it with "data:image/png;base64,")
// (method 1045).
func (c *Client) FileThumbnail(ctx context.Context, storage domain.Storage, filename string) (string, error) {
	if storage == "" {
		storage = domain.StorageLocal
	}
	var r struct {
		Thumbnail string `json:"thumbnail"`
	}
	err := c.Call(ctx, MethodGetFileThumbnail, struct {
		Storage  domain.Storage `json:"storage_media"`
		FileName string         `json:"file_name"`
	}{storage, filename}, &r)
	return r.Thumbnail, err
}

// DeleteFiles deletes files (method 1047).
func (c *Client) DeleteFiles(ctx context.Context, storage domain.Storage, paths []string) error {
	if len(paths) == 0 {
		return errors.New("replicator: delete: no files given")
	}
	if storage == "" {
		storage = domain.StorageLocal
	}
	return c.Call(ctx, MethodDeleteFile, struct {
		Storage domain.Storage `json:"storage_media"`
		Paths   []string       `json:"file_path"`
	}{storage, paths}, nil)
}

// RequestPrinterDownload asks the printer to fetch a file from url itself
// (method 1057). Progress shows in status as sub_status 1081/1082/1086.
func (c *Client) RequestPrinterDownload(ctx context.Context, filename, url, md5, taskID string) error {
	return c.Call(ctx, MethodSetPrinterDownloadFile, struct {
		Filename string `json:"filename"`
		URL      string `json:"url"`
		MD5      string `json:"md5"`
		TaskID   string `json:"taskID"`
	}{filename, url, md5, taskID}, nil)
}

// CancelPrinterDownload cancels a RequestPrinterDownload (method 1058).
func (c *Client) CancelPrinterDownload(ctx context.Context, taskID string) error {
	return c.Call(ctx, MethodCancelPrinterDownload, map[string]string{"taskID": taskID}, nil)
}

// ---- history ----

// DeleteHistory deletes history entries by task ID (method 1038,
// {"list":[...]}).
func (c *Client) DeleteHistory(ctx context.Context, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return errors.New("replicator: delete history: no task IDs given")
	}
	return c.Call(ctx, MethodHistoryDelete, map[string][]string{"list": taskIDs}, nil)
}

// FileDetail returns slicing metadata for a file (method 1046).
func (c *Client) FileDetail(ctx context.Context, storage domain.Storage, filename, dir string) (*domain.FileDetail, error) {
	if storage == "" {
		storage = domain.StorageLocal
	}
	var raw json.RawMessage
	err := c.Call(ctx, MethodGetFileDetail, struct {
		Storage  domain.Storage `json:"storage_media"`
		Filename string         `json:"filename"`
		Dir      string         `json:"dir,omitempty"`
	}{storage, filename, dir}, &raw)
	if err != nil {
		return nil, err
	}
	fd, err := decodeFileDetail(raw)
	if err != nil {
		return nil, fmt.Errorf("replicator: decoding file detail: %w", err)
	}
	return fd, nil
}

// DiskInfo returns storage capacity (method 1048).
func (c *Client) DiskInfo(ctx context.Context) (*domain.DiskInfo, error) {
	var raw json.RawMessage
	if err := c.Call(ctx, MethodGetCapacity, nil, &raw); err != nil {
		return nil, err
	}
	d, err := decodeDiskInfo(raw)
	if err != nil {
		return nil, fmt.Errorf("replicator: decoding disk info: %w", err)
	}
	return d, nil
}

// History returns the print history (method 1036). TaskStatus 1 is a
// finished print. TimeLapseVideoURL is relative: the frames (e.g.
// "picture/<file>.gcode20261125064414") while TimeLapseVideoStatus is 1,
// the video once it is 2.
func (c *Client) History(ctx context.Context) (*domain.History, error) {
	var raw json.RawMessage
	if err := c.callWithin(ctx, 30*time.Second, MethodGetHistoryTask, nil, &raw); err != nil {
		return nil, err
	}
	h, err := decodeHistory(raw)
	if err != nil {
		return nil, fmt.Errorf("replicator: decoding history: %w", err)
	}
	return h, nil
}

// ---- timelapse ----

// GenerateTimelapse has the printer build the timelapse video of the frames
// at url, a history entry's TimeLapseVideoURL (method 1051, which Elegoo's
// web UI calls GetTimeLapseVideoList), and returns the path to download the
// video from. The printer builds it after answering: its status shows main
// state 12 with sub-status 3020, then 3021 (built) or 3022 (failed). Error
// 1019 is domain.ErrTimelapseFailed and 1020 domain.ErrTimelapseNotFound.
func (c *Client) GenerateTimelapse(ctx context.Context, url string) (string, error) {
	if url == "" {
		return "", errors.New("replicator: generate timelapse: no url given")
	}
	var r struct {
		URL string `json:"url"`
	}
	if err := c.callWithin(ctx, timelapseTimeout, MethodGenerateTimeLapseVideo, map[string]string{"url": url}, &r); err != nil {
		return "", err
	}
	if r.URL == "" {
		return "", errors.New("replicator: generate timelapse: the printer returned no video url")
	}
	return r.URL, nil
}
