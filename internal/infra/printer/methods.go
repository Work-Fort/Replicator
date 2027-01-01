package printer

// Method is a CC2 JSON-RPC method number.
//
// Names follow the Rt enum in Elegoo's LAN web UI that ships with
// ElegooSlicer (resources/plugins/elegoolink/web/lan_service_web/index.html);
// the subset also present in elegoo-link's COMMAND_MAPPING_TABLE
// (src/lan/adapters/elegoo_fdm_cc2/elegoo_fdm_cc2_message_adapter.cpp)
// carries the same numbers. See PROTOCOL.md.
type Method int

const (
	MethodGetSystemInfo          Method = 1001 // attributes: model, sn, hostname, versions
	MethodGetBasicInfo           Method = 1002 // full status snapshot
	MethodGetMachineStatus       Method = 1003
	MethodGetFanInfo             Method = 1004
	MethodGetPrintsInfo          Method = 1005
	MethodGetHomeStatus          Method = 1006
	MethodUrgentStop             Method = 1007 // emergency stop
	MethodSetPrintConfig         Method = 1019
	MethodStartPrint             Method = 1020
	MethodPausePrint             Method = 1021
	MethodCancelPrint            Method = 1022 // stop
	MethodResumePrint            Method = 1023
	MethodFeed                   Method = 1024 // single-extruder filament load
	MethodRetreat                Method = 1025 // single-extruder filament unload
	MethodXYZHomeControl         Method = 1026
	MethodXYZMoveControl         Method = 1027
	MethodTemperatureControl     Method = 1028
	MethodLightSwitch            Method = 1029
	MethodFanControl             Method = 1030
	MethodPrintSpeedControl      Method = 1031
	MethodAutoLeveling           Method = 1032
	MethodVibrationOptimize      Method = 1033
	MethodPIDDetect              Method = 1034
	MethodOneKeyCheck            Method = 1035
	MethodGetHistoryTask         Method = 1036
	MethodGetHistoryTaskDetail   Method = 1037
	MethodHistoryDelete          Method = 1038
	MethodOTAUpgrade             Method = 1039
	MethodGetLivingVideoURL      Method = 1042
	MethodSetDeviceName          Method = 1043
	MethodGetFileList            Method = 1044
	MethodGetFileThumbnail       Method = 1045
	MethodGetFileDetail          Method = 1046
	MethodDeleteFile             Method = 1047
	MethodGetCapacity            Method = 1048
	MethodGenerateTimeLapseVideo Method = 1051 // builds a timelapse video; GetTimeLapseVideoList in WEB's enum
	MethodHeartbeat              Method = 1052
	MethodStartVideoStream       Method = 1054
	MethodSetMonoFilamentInfo    Method = 1055
	MethodSetPrinterDownloadFile Method = 1057 // printer pulls a file from a URL
	MethodCancelPrinterDownload  Method = 1058
	MethodGetMonoFilamentInfo    Method = 1061
	MethodGetAIDetection         Method = 1062
	MethodSetAIDetection         Method = 1063
	MethodLoadFilament           Method = 2001 // Canvas load
	MethodUnloadFilament         Method = 2002 // Canvas unload
	MethodSetFilamentInfo        Method = 2003 // Canvas spool metadata
	MethodSetAutoRefill          Method = 2004
	MethodGetCanvasInfo          Method = 2005
	MethodStatusReport           Method = 6000 // pushed status delta
	MethodSystemReport           Method = 6008 // pushed attributes
	MethodDiscovery              Method = 7000 // UDP discovery probe
)

var methodNames = map[Method]string{
	MethodGetSystemInfo: "GetSystemInfo", MethodGetBasicInfo: "GetBasicInfo",
	MethodGetMachineStatus: "GetMachineStatus", MethodGetFanInfo: "GetFanInfo",
	MethodGetPrintsInfo: "GetPrintsInfo", MethodGetHomeStatus: "GetHomeStatus",
	MethodUrgentStop: "UrgentStop", MethodSetPrintConfig: "SetPrintConfig",
	MethodStartPrint: "StartPrint", MethodPausePrint: "PausePrint",
	MethodCancelPrint: "CancelPrint", MethodResumePrint: "ResumePrint",
	MethodFeed: "Feed", MethodRetreat: "Retreat",
	MethodXYZHomeControl: "XYZHomeControl", MethodXYZMoveControl: "XYZMoveControl",
	MethodTemperatureControl: "TemperatureControl", MethodLightSwitch: "LightSwitch",
	MethodFanControl: "FanControl", MethodPrintSpeedControl: "PrintSpeedControl",
	MethodAutoLeveling: "AutoLeveling", MethodVibrationOptimize: "VibrationOptimize",
	MethodPIDDetect: "PIDDetect", MethodOneKeyCheck: "OneKeyCheck",
	MethodGetHistoryTask: "GetHistoryTask", MethodGetHistoryTaskDetail: "GetHistoryTaskDetail",
	MethodHistoryDelete: "HistoryDelete", MethodOTAUpgrade: "OTAUpgrade",
	MethodGetLivingVideoURL: "GetLivingVideoUrl", MethodSetDeviceName: "SetDeviceName",
	MethodGetFileList: "GetFileList", MethodGetFileThumbnail: "GetFileThumbnail",
	MethodGetFileDetail: "GetFileDetail", MethodDeleteFile: "DeleteFile",
	MethodGetCapacity: "GetCapacity", MethodGenerateTimeLapseVideo: "GetTimeLapseVideoList",
	MethodHeartbeat: "Heartbeat", MethodStartVideoStream: "StartVideoStream",
	MethodSetMonoFilamentInfo: "SetMonoFilamentInfo", MethodSetPrinterDownloadFile: "SetPrinterDownloadFile",
	MethodCancelPrinterDownload: "CancelPrinterDownloadFile", MethodGetMonoFilamentInfo: "GetMonoFilamentInfo",
	MethodGetAIDetection: "GetAIDetectionSettings", MethodSetAIDetection: "SetAIDetectionSettings",
	MethodLoadFilament: "LoadFilamenting", MethodUnloadFilament: "UnloadFilamenting",
	MethodSetFilamentInfo: "SetFilamentInfo", MethodSetAutoRefill: "SetAutoFillFilament",
	MethodGetCanvasInfo: "GetCanvasInfo", MethodStatusReport: "MessageAutoReport",
	MethodSystemReport: "SystemAutoReport", MethodDiscovery: "Discovery",
}

func (m Method) String() string {
	if n, ok := methodNames[m]; ok {
		return n
	}
	return "Method(" + itoa(int(m)) + ")"
}
