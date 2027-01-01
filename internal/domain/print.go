package domain

// SlotMapItem maps G-code tool T (0-based) to a Canvas Spool.
type SlotMapItem struct {
	T        int
	CanvasID int
	TrayID   int // 0-based: TrayID 0 is Spool 1
}

// PrintConfig is the "config" object of start print. Field meanings from
// ElegooFdmCC2MessageAdapter::convertRequest (START_PRINT).
type PrintConfig struct {
	// DelayVideo enables the time-lapse. elegoo-link forces it false
	// unless the printer reports external_device.chassis_camera.configured
	// == 1.
	DelayVideo bool
	// PrinterCheck is elegoo-link's autoBedLeveling: level before printing.
	PrinterCheck bool
	// BedLevelForce forces leveling even if mesh data exists. If start
	// fails with CodeBedMeshDataMissing, Elegoo's web UI retries with this
	// set.
	BedLevelForce bool
	// PrintLayout is the plate: "A" textured, "B" smooth.
	PrintLayout PrintLayout
	// SlotMap maps each G-code tool to a Canvas Spool. Empty means a
	// single-material start (no Canvas): slot_map is left out, and so is
	// bedlevel_force unless it is set, as the printer's own web UI sends it.
	// elegoo-link's empty slot_map started a print with no Canvas attached
	// that paused with exception 1210 (Canvas communication error).
	SlotMap []SlotMapItem
}

// StartPrintParams are the parameters of method 1020.
type StartPrintParams struct {
	Filename string
	Storage  Storage // default local
	Config   PrintConfig
}

// TemperatureParams sets heater targets in °C. Nil fields are not sent.
type TemperatureParams struct {
	Extruder  *float64
	HeaterBed *float64
}

// FanParams sets fan speeds in percent (0-100). Nil fields are not sent.
type FanParams struct {
	Fan    *int // model (part cooling) fan
	BoxFan *int // chamber/chassis fan
	AuxFan *int // auxiliary fan
}

// FileListParams selects a page of files (method 1044).
type FileListParams struct {
	Storage Storage
	Dir     string // only sent when set; u-disk uses "/"
	Offset  int
	Limit   int
}

// FileList is the result of method 1044.
type FileList struct {
	Files  []FileInfo
	Offset int
	Total  int
}

// FileInfo is one file_list entry.
type FileInfo struct {
	Filename          string
	Type              string // "file" or a directory
	Size              int64
	CreateTime        int64
	Layer             int   // total layers
	PrintTime         int64 // estimated seconds
	TotalFilamentUsed float64
	LastPrintTime     int64
	TotalPrintTimes   int
	ColorMap          []ColorMapEntry
}

// ColorMapEntry is one filament the G-code uses: tool T with its colour and
// material. Use it to build a StartPrint SlotMap.
type ColorMapEntry struct {
	T     int
	Color string
	Name  string
}

// FileDetail is the result of method 1046. Reported holds every field.
type FileDetail struct {
	Filename          string
	Layer             int
	PrintTime         int64
	TotalFilamentUsed float64
	ColorMap          []ColorMapEntry
	// Reported is everything the printer reported, under the printer's own
	// names; for diagnostics.
	Reported map[string]any
}

// DiskInfo is the result of method 1048 ("GetCapacity").
type DiskInfo struct {
	Internal DiskUsage
	USB      *DiskUsage // nil without a USB disk
}

// DiskUsage is one storage device's capacity.
type DiskUsage struct {
	TotalBytes int64
	UsedBytes  int64
}

// HistoryTask is one history_task_list entry (method 1036).
type HistoryTask struct {
	TaskID                 string
	TaskName               string
	BeginTime              int64
	EndTime                int64
	TaskStatus             int
	TimeLapseVideoStatus   int
	TimeLapseVideoURL      string
	TimeLapseVideoSize     int64
	TimeLapseVideoDuration int64
}

// History is the result of method 1036.
type History struct {
	Tasks []HistoryTask
}

// UploadProgress reports upload progress after each chunk. Return false to
// cancel the upload.
type UploadProgress func(sent, total int64) bool

// UploadOptions are optional settings for Upload and UploadFile.
type UploadOptions struct {
	// Progress is called after each chunk.
	Progress UploadProgress
	// ChunkSize overrides UploadChunkSize (for tests).
	ChunkSize int
}
