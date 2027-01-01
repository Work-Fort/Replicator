# CC2 LAN protocol: what `internal/infra/printer` implements

This is a reference for the Elegoo Centauri Carbon 2 LAN protocol as this package implements it, with the Elegoo source each piece comes from. Where Elegoo's sources disagree with each other or with pycentauri, Elegoo wins.

## Sources

| Tag | Source |
|---|---|
| **EL** | `elegoo-link` (Elegoo's official SDK, v1.0.6). CC2 code is in `src/lan/adapters/elegoo_fdm_cc2/`: `*_protocol.cpp` (MQTT), `*_message_adapter.cpp` (methods and payloads), `*_http_transfer.cpp` (upload/download), `*_discovery_strategy.cpp`. The generic MQTT session is in `src/lan/protocols/mqtt_protocol.cpp`, and reconnects in `connection_manager_base.cpp`. |
| **SL** | ElegooSlicer, `src/slic3r/Utils/Elegoo/`. |
| **WEB** | Elegoo's LAN web UI that ships with ElegooSlicer: `/opt/elegoo-slicer/resources/plugins/elegoolink/web/lan_service_web/index.html`. It is a minified Vue bundle, so we cite it by identifiers: the method enum `Rt`, the error enum `bh`, the MQTT client class (`xf`, which has `requestRegister`, `onReceiveMessage` and so on), and the `printer-mqtt` store that builds every request. |
| **PY** | pycentauri 0.9.1 (community), used only to fill gaps. |

**How the slicer reaches the CC2.** ElegooSlicer links elegoo-link directly: `ElegooPrinterNetwork.cpp` calls `ElegooLink::getInstance()`, and `ElegooPluginNetwork` is a stub. The printer's device page is the bundled web UI (the `webUrl` in `printer_list.json` points at it). The web UI opens its own MQTT session over WebSocket on port 9001. While this package was being tested, the slicer process held three connections to the printer: 1883 (SDK), 9001 (web UI) and 8080 (camera).

elegoo-link's own CC2 method table enables only 1001, 1002, 6000, 6008, 1020, 1021, 1022, 1043, 2004, 2005, 1057 and 1058. Every other method appears there commented out (with the same numbers). The web UI uses all of them, so the web UI is the authority for those methods.

## Session (MQTT)

| Item | Value | Source |
|---|---|---|
| Broker | `tcp://<host>:1883`, MQTT 3.1.1, clean session, keepalive 60 s, no library auto-reconnect | EL `processConnectionUrl`, `MqttProtocol::Impl::doConnect` |
| Credentials | username `elegoo`, password = access code | EL `configureConnectionOptions` (accessCode mode) |
| Client ID | `1_PC_` + random digits (EL uses 4 digits, 1000–9999; **we use 10**, see below) | EL `ElegooCC2MqttProtocol` constructor |
| Serial number | taken from options, or from `GET /system/info?X-Token=<code>` with header `X-Token` → `system_info.sn` | EL `validateConnectionParams` |
| Subscribe (QoS 1) | `elegoo/<sn>/<cid>/api_response`, `elegoo/<sn>/api_status`, `elegoo/<sn>/<cid>_req/register_response` | EL `getSubscriptionTopics` |
| Register | publish `elegoo/<sn>/api_register` `{"client_id":<cid>,"request_id":"<cid>_req"}`, then wait 3 s for `register_response` | EL `performRegistration`, `getRegistrationTimeoutMs` |
| Register reply | `{"client_id":<cid>,"error":"ok"}`. `"too many clients"` → `ErrTooManyClients`. `"already registered"` is accepted (WEB does; EL would fail on it). Anything else → `RegistrationError`. A `client_id` mismatch fails. | EL `validateRegistrationResponse`; WEB `onReceiveMessage`, enum `Ob` |
| Requests | publish `elegoo/<sn>/<cid>/api_request` QoS 1 `{"id":N,"method":M,"params":{...}}`, with `params` `{}` when there are none. Ids count up from 100000. | EL `convertRequest`, `generatePrinterRequestId`, `sendCommand` |
| Responses | `{"id":N,"method":M,"result":{"error_code":0,...}}` on our `api_response`. A non-zero `error_code` → `*PrinterError`; a missing one is an error. | EL `convertToResponse` |
| Heartbeat | every 10 s publish `{"type":"PING"}` to our `api_request`; the printer answers `{"type":"PONG"}`. If no PONG arrives for 65 s, or 3 sends fail, reconnect. | EL `isHeartbeatEnabled`, `createHeartbeatMessage`, `heartbeatLoop` |
| Reconnect | every 5 s: run the full connect → subscribe → register again with the **same** client ID | EL `ConnectionManagerBase::reconnectLoop` |
| Default request timeout | 15 s. Lifecycle commands get 90 s, home 50 s, move 25 s, filament load/unload 5 min. | EL `BasePrinter::getDefaultTimeout`; WEB per-call timeouts; PY (resume takes longer than 15 s) |
| Status after connect | poll 1002 every 2 s until one succeeds | EL `BasePrinter::statusPollingThreadFunc` |

### Coexisting with the slicer and other clients

The CC2 limits how many clients may *register*. When the limit is reached it answers registration with `"too many clients"`. EL maps that to `PRINTER_CONNECTION_LIMIT_EXCEEDED` and disconnects, and WEB shows "ConnectionLimitExceeded". Registration is per client, so a rejected client does not displace anyone. The only way to knock another client off is an MQTT **client-ID collision**: the broker drops the older session.

This package therefore:
- never reuses or guesses another client's ID. EL draws from only 9000 IDs, so a collision with the slicer's `1_PC_NNNN` session is 1 in 9000 per connection, and the two clients would then keep kicking each other off with every reconnect. We keep the `1_PC_` prefix but use 10 random digits. The firmware accepts longer suffixes: PY uses 12–14 digits, and our 10-digit IDs registered fine on firmware 02.01.01.07.
- subscribes to its own three topics only, like EL. PY subscribes to `elegoo/<sn>/#` and so also receives other clients' traffic.
- checks the registration `error` field. **PY does not**: it treats any message on `register_response` as success. The likely cause of the earlier failure (a second pycentauri connection timing out on 1002 while the slicer worked) is that the printer answered `"too many clients"`, pycentauri believed it was registered anyway, and the printer then ignored its requests. This is consistent with the evidence, but we did not reproduce it, because that would mean deliberately filling the client limit.
- sends the PING heartbeat. PY notes that the printer expires registrations that go quiet.

The client limit itself is not in any Elegoo source and is unconfirmed.

## Pushed events

| Method | Topic | Handling | Source |
|---|---|---|---|
| 6000 status delta | `api_status` (also accepted on `api_response`) | Deep-merged into the last full 1002 result: objects merge, arrays and scalars overwrite, `exception_code` is replaced whole. Dropped until a full status exists. A push is continuous when its `id` is the previous id + 1 or 0. After 5 non-continuous pushes, drop the push and re-request 1002. A 1002 result and the pushes are applied, and passed to `OnStatus`, in the order they arrive. A 1002 result can have been composed before a push that arrived ahead of it, so what was pushed since the request is merged over the result, and a result is dropped once that of a later request was applied. | EL `handlePrinterStatus`, `mergeStatusUpdateJson`, `checkStatusEventContinuity` |
| 6008 attributes | same | Passed to `OnAttributes` | EL `convertToEvent` |

## Methods

Status codes and payloads follow the source shown. "verified" means a live call on firmware 02.01.01.07 matched it.

| Method | Go | Params | Source |
|---|---|---|---|
| 1001 GetSystemInfo | `Attributes` | — | EL; verified (`machine_model`, `sn`, `hostname`, `software_version.ota_version`, ...) |
| 1002 GetBasicInfo | `Status`, `LatestStatus` | — | EL; verified (full status) |
| 1007 UrgentStop | `EmergencyStop` | — | WEB |
| 1020 StartPrint | `StartPrint` | `{"filename","storage_media","config":{"delay_video","printer_check","bedlevel_force","print_layout":"A"\|"B","slot_map":[{"t","canvas_id","tray_id"}]}}`; without a Canvas, no `slot_map` (see the notes) | EL `convertRequest` START_PRINT; WEB for the no-Canvas shape. The payload was verified on the printer before this work. |
| 1021 / 1022 / 1023 | `PausePrint` / `StopPrint` / `ResumePrint` | `{}` | EL (1021, 1022); WEB (1023). WEB omits `params` entirely; we send `{}` like EL. |
| 1024 / 1025 Feed / Retreat | `Feed` / `Retreat` | — | WEB |
| 1026 XYZHomeControl | `HomeAxes` | `{"homed_axes":"xyz"}` (lowercase) | EL HOME_AXES; WEB |
| 1027 XYZMoveControl | `MoveAxis` | `{"axes":"z","distance":-1.5}` | EL MOVE_AXES; WEB |
| 1028 TemperatureControl | `SetTemperature` | `{"extruder":215}` and/or `{"heater_bed":60}` | EL SET_TEMPERATURE; WEB. Ranges 0–300 / 0–120 come from EL capabilities. |
| 1029 LightSwitch | `SetLight` | `{"power":0\|1}` | WEB; PY agrees |
| 1030 FanControl | `SetFans` | `{"fan","box_fan","aux_fan"}`, percent 0–100 | EL SET_FAN_SPEED; WEB. Status reports fan speed as 0–255 (WEB scales it by `*100/255`; verified 255.0 and 25.5). |
| 1031 PrintSpeedControl | `SetSpeedMode` | `{"mode":0..3}` (silent, balanced, sport, ludicrous) | EL; WEB enum `LW` |
| 1032 / 1033 / 1034 | `AutoLevel` / `VibrationOptimize` / `PIDDetect` | — | WEB |
| 1035 OneKeyCheck | `SelfCheck` | `{"ringing_optimize","pid_check","auto_bed_leveling"}` | WEB |
| 1036 GetHistoryTask | `History` | — | WEB; verified (`history_task_list`). Each entry has `time_lapse_video_status` (0 none, 1 frames only, 2 video built, 3 failed; WEB enum `J3`), `time_lapse_video_url` (relative: the frames, e.g. `picture/<file>.gcode<YYYYMMDDhhmmss>`, or the video once built), `time_lapse_video_size` and `time_lapse_video_duration`. |
| 1038 HistoryDelete | `DeleteHistory` | `{"list":[task_id,...]}` | WEB |
| 1042 GetLivingVideoUrl | `LiveVideoURL` | — | WEB; verified (`http://<ip>:8080/?action=stream`) |
| 1043 SetDeviceName | `SetPrinterName` | `{"hostname"}` | EL; WEB |
| 1044 GetFileList | `ListFiles` | `{"storage_media","dir"?,"offset","limit"}` | WEB; verified |
| 1045 GetFileThumbnail | `FileThumbnail` | `{"storage_media","file_name"}` → `thumbnail` (base64 PNG) | WEB. EL's comment calls 1045 "export timelapse"; WEB's enum and call site say thumbnail. |
| 1046 GetFileDetail | `FileDetail` | `{"storage_media","filename","dir"?}` | WEB |
| 1047 DeleteFile | `DeleteFiles` | `{"storage_media","file_path":[...]}` | WEB; PY agrees |
| 1048 GetCapacity | `DiskInfo` | — → `{"internal":{total_bytes,used_bytes},"usb":{...}}` | WEB; verified (PY's flat shape is wrong) |
| 1051 GetTimeLapseVideoList | `GenerateTimelapse` | `{"url":<time_lapse_video_url>}` → `{"url":<video path>}` | WEB (`exportTimeLapse`). Misnamed: it **builds** the video of a print's frames, it lists nothing. The answer comes at once (WEB allows 180 s); the printer then shows main state 12 (video composing) with sub-status 3020, and 3021 when the video is built or 3022 when it failed. Error 1019: generation failed; 1020: no such timelapse. WEB then downloads the answer's `url` with `/download` (local storage); an entry already at status 2 is downloaded from its `time_lapse_video_url` without building it again. WEB enables the export only while the printer is idle, and builds one video at a time. Not tested live. |
| 1057 / 1058 | `RequestPrinterDownload` / `CancelPrinterDownload` | `{"filename","url","md5","taskID"}` / `{"taskID"}` | EL |
| 2001 / 2002 | `LoadFilament` / `UnloadFilament` | `{"canvas_id","tray_id"}` | WEB |
| 2003 SetFilamentInfo | `SetFilamentInfo` | `{"canvas_id","tray_id","brand","filament_type","filament_name","filament_code","filament_color","filament_min_temp","filament_max_temp"}` | WEB (filament edit dialog) |
| 2004 SetAutoFillFilament | `SetAutoRefill` | `{"auto_refill":bool}` | EL; WEB |
| 2005 GetCanvasInfo | `CanvasStatus` | — → `canvas_info` | EL `handleCanvasStatus`; verified. With no Canvas attached the printer still lists one: `connected` 0, four empty trays (all `tray_id` 0), `active_tray_id` -1. Only a `connected` entry is a Canvas (WEB). |
| any | `Call` | raw | — |

Storage values are `local`, `u-disk` and `sd-card` (EL maps `udisk`→`u-disk` and `sdcard`→`sd-card`; WEB enum `kn`). For u-disk prints, WEB adds a leading `/` to the filename, and `StartPrint` does the same.

**Start print notes (EL).** `printer_check` is EL's `autoBedLeveling`. `print_layout` is `"A"` for `heatedBedType` 0 (textured) and `"B"` otherwise (smooth). EL forces `delay_video` to false unless status reports `external_device.chassis_camera.configured == 1`; we pass the caller's value through. If the printer answers start print with error 1026 (bed mesh missing), WEB retries with `bedlevel_force: true`; we return the error and leave the retry to the caller. With a Canvas, `slot_map` is sent with an entry per tool, and every other key too (EL). Without a Canvas, WEB's start dialog (single-colour branch, logged as "MQTT单色打印") sends only `{"filename","storage_media","config":{"delay_video","printer_check","print_layout"}}`: no `slot_map`, no `bedlevel_force`; WEB takes the multi-colour branch only when a `canvas_list` entry has `connected` set. EL always sends `slot_map`, `[]` when empty. With no Canvas attached, EL's shape (`"bedlevel_force":false,"slot_map":[]`) started a print that paused at layer 0 with exception 1210 (Canvas communication error); the touchscreen started the same file fine minutes later (2026-12-04, firmware 02.01.01.13). We send WEB's single-colour shape when there is no slot map, plus `bedlevel_force: true` when it is set. Not yet verified on the printer that this shape avoids 1210.

**Error codes.** These come from the WEB enum `bh`, which agrees with EL's comment table in `convertRequestErrorToElegooError`. See `errors.go`.

**Status fields (verified).** `machine_status{status,sub_status,sub_status_reason_code,progress,exception_status}`, `print_status{filename,uuid,state,current_layer,print_duration,total_duration,remaining_time_sec,...}`, `extruder`/`heater_bed{temperature,target}`, `ztemperature_sensor`, `fans{fan,aux_fan,box_fan,controller_fan,heater_fan}{speed}`, `led{status}`, `gcode_move{x,y,z,extruder,speed,speed_mode}`, `tool_head{homed_axes}`, `external_device{camera,u_disk,type}`. EL reads `toolhead` and `gcode_move_inf`, but the firmware sends `tool_head` and `gcode_move`, as WEB reads them. The firmware does not send `print_status.total_layer`; take the total from the file list's `layer`. State and sub-state names come from EL `handlePrinterStatus`.

**The Canvas in the status.** A full status (1002) may come without `canvas_info` (seen on the printer: a client that connects in the middle of a print gets none, and none is pushed while nothing about the Canvas changes), and since a full status replaces the merged one, a `canvas_info` that was pushed is gone again with the next 1002. What the Canvas holds is therefore read with 2005; the daemon's spool tracking does so whenever a status comes without it (see `service.SpoolService`).

**Canvas tray status.** `tray_list[].status` is 0 empty, 1 ready (filament in the Canvas, WEB enum `preViewLoad`), and 2 loaded into the toolhead. Users see trays as Spools 1-4; `tray_id` is 0-based.

**Loading filament during a pause.** The web UI enables its load button when the printer is idle, homing, or printing with sub-status 2502 or 2505 (paused), for a tray that is not the loaded one and not empty (WEB `feedBtnDisabled`); it then sends 2001 with only `canvas_id` and `tray_id` (no temperatures, no unload first) and waits up to 5 minutes for the answer. The jam fallback, which the daemon does not run, relies on this. Not tested live. A stale code: after a print is resumed from an exception, `exception_status` goes on listing its code (seen with 1263); `exception.exception_code[code].time` is taken as the time it was raised.

**Exception codes.** `machine_status.exception_status` and the keys of `exception.exception_code` hold the codes. Their names come from the WEB enum `Gc` and the English `exceptionCode.*` strings (see `exceptions.go`). 109 and 1211 are filament runouts; 1301 is a spaghetti (print defect) detection. `Status.ExceptionCodes` returns the union of both fields.

**Starting a print the slicer's way** (EL `sendPrintTask`, PrintHost `perform_job`):

- The printer counts as not busy when it is idle, or when sub-status 2077 (print completed) is showing. EL checks up to 10 times, 1 s apart, before a start, and once before an upload (`sendPrintFile`).
- **We differ from EL on uploads.** The daemon also uploads while the printer is printing (state 2, which includes paused), unless the name is that of `print_status.filename`, or the printer names no file. Other states are still refused. The check is EL's own: `elegoo-link`'s `uploadFile` and `ElegooFdmCC2HttpTransfer::doUpload` check no printer state, and map an HTTP 429 from the printer to "printer busy". Elegoo's LAN web UI also enables its import button only when the printer is idle, so whether the firmware accepts an upload during a print is not confirmed.
- `print_layout` is "B" for the Cool Plate (smooth side) and "A" for every other bed type.
- `slot_map[].t` is the G-code tool from the file's `color_map`, which may be sparse: a single-colour file can use only T1.
- With a Canvas, EL sets auto-refill (2004) just before the start.
- On error 1026 (bed mesh missing) with `printer_check` on, EL retries once with `bedlevel_force: true`.
- The uploaded name is the model name plus `.gcode`.

## HTTP

| Item | Detail | Source |
|---|---|---|
| Upload | MD5 of the whole file (lowercase hex) first, then sequential `PUT /upload` chunks of ≤ 1 MiB with headers `Content-Type: application/octet-stream`, `Content-Length`, `Content-Range: bytes s-e/total`, `X-File-Name`, `X-File-MD5`, `X-Token: <code>`, `User-Agent: ElegooLink/1.0.6`, `Accept: application/json`. Each chunk must return HTTP 200 with `{"error_code":0}`. 401 / error 1000 → `ErrUnauthorized`; 403 and 429 are also errors. Progress is reported per chunk. | EL `ElegooFdmCC2HttpTransfer::doUpload`, `uploadChunkWithSession` |
| Download | `GET /download[/udisk\|/sdcard]?X-Token=<code>&file_name=<path>` | EL `generateDownloadUrl`, `doDownload` |
| Camera | 1042 gives the MJPEG URL (port 8080, mjpg-streamer style `?action=stream`). `Snapshot` reads the first multipart JPEG part, then closes the stream. | WEB `getLivingVideoUrl`; verified |
| Discovery | UDP broadcast to every interface on port 52700, sending EL's literal `{"id": 0, "method": 7000}` text. Replies carry `result{host_name,machine_model,sn,token_status,lan_status}`. Collect for 5 s. | EL `ElegooFdmCC2DiscoveryStrategy`, `printer_discovery.cpp` |

## Not confirmed / deliberately left out

- **Download URL.** EL builds `/download?X-Token=…?file_name=…` (two `?`, which looks like a bug). We send a well-formed query string. Download was not tried live.
- **Upload UUID.** EL generates an upload UUID but never sends it, so we don't either. EL also "succeeds" on an empty file without sending anything; we return an error instead.
- **Writes not tested live** (a print was running): start, pause, resume, stop, upload, delete, temperature, fans, light, speed, home, move, refill, load/unload, filament info, rename, calibration, printer download, timelapse generation and download. Their payloads are unit-tested against the sources above. The start payload had already been verified on the printer.
- **Not implemented** (available through `Call`): 1003–1006 (partial status getters), 1019 SetPrintConfig, 1037 history detail (params unknown), 1039 OTA upgrade (deliberately omitted), 1052 method heartbeat (EL uses `{"type":"PING"}` instead), 1054 start video stream, 1055/1061 mono filament info, 1062/1063 AI detection settings.
- **The registration client limit** and **why pycentauri's second session timed out** (see Coexisting) are inferred, not reproduced.
- **Discovery** was tested live. A unicast probe to the printer gets the reply. On this workstation the broadcast probe gets nothing back, because `ufw` drops the reply: it comes from the printer's address, not the broadcast address, so it matches no conntrack entry. This is a host firewall issue. To find printers through such a firewall, set `DiscoverOptions.Targets` or allow UDP from port 52700.
