package domain

import (
	"sort"
	"strconv"
)

// exceptionNames describes the printer's exception codes, as reported in
// machine_status.exception_status and exception.exception_code. Codes and
// names come from the exception enum (Gc) and the English exceptionCode.*
// strings in Elegoo's LAN web UI; codes whose text is built at runtime there
// (motor drivers, runouts, extrusion and cutter faults) are described from
// their enum names.
var exceptionNames = map[int]string{
	101:  "Failed to heat the bed",
	102:  "Heated bed temperature sensor disconnected",
	103:  "Failed to heat the nozzle",
	104:  "Nozzle temperature sensor disconnected",
	105:  "Nozzle temperature sensor shorted",
	106:  "Heated bed temperature sensor shorted",
	107:  "Toolhead overheating protection",
	108:  "Heated bed overheating protection",
	109:  "Filament runout",
	205:  "Chamber temperature sensor disconnected",
	206:  "Chamber temperature sensor shorted",
	304:  "Failed to home the Z axis",
	401:  "Accelerometer chip error",
	605:  "Pressure sensor data error",
	701:  "Mainboard fan error",
	702:  "Heatbreak fan error",
	703:  "Model fan error",
	704:  "Leveling failed",
	705:  "Auxiliary fan error",
	706:  "Case fan error",
	707:  "Toolhead front cover detached",
	801:  "Mainboard-extruder communication error",
	802:  "Leveling sensor control board communication error",
	803:  "A critical system error occurred",
	901:  "Chamber temperature is too high",
	902:  "Chamber overheating protection",
	903:  "Mainboard drive unit overheating protection",
	904:  "Insufficient USB drive storage space",
	905:  "USB drive read error",
	906:  "Version update failed",
	1101: "Failed to open the exhaust vent",
	1102: "Failed to close the exhaust vent",
	1103: "X motor driver error",
	1104: "Y motor driver error",
	1105: "Z motor driver error",
	1106: "Extruder motor driver error",
	1210: "Canvas communication error",
	1211: "Canvas filament runout",
	1220: "Extruder error",
	1231: "Filament cut failed",
	1232: "Cutter handle not released",
	1241: "Loading error",
	1242: "Failed to unload filament at the toolhead",
	1243: "Toolhead extrusion failed",
	1244: "Toolhead extrusion failed",
	1251: "Toolhead extrusion failed",
	1252: "Failed to unload filament at the toolhead",
	1261: "Toolhead front cover detached",
	1262: "Cutter handle not released",
	1263: "Toolhead extrusion failed",
	1264: "Toolhead extrusion failed",
	1265: "Toolhead extrusion failed",
	1266: "Filament detection error at the toolhead; clear the toolhead and PTFE tube before resuming",
	1267: "No filament detected at the toolhead; the filament may be broken inside the PTFE tube",
	1300: "Print file unavailable",
	1301: "Spaghetti (noodle) defect detected",
	1302: "Foreign object detected on the bed",
}

// ExceptionName describes a printer exception code.
func ExceptionName(code int) string {
	if n, ok := exceptionNames[code]; ok {
		return n
	}
	return "Exception " + strconv.Itoa(code)
}

// IsFilamentRunout reports whether code is a runout (direct feed or Canvas).
func IsFilamentRunout(code int) bool { return code == 109 || code == 1211 }

// ExceptionCodes returns the active exception codes of a status, sorted: the
// union of machine_status.exception_status and the keys of
// exception.exception_code.
func (s *Status) ExceptionCodes() []int {
	seen := map[int]bool{}
	var out []int
	add := func(c int) {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, c := range s.MachineStatus.ExceptionStatus {
		add(c)
	}
	if s.Exception != nil {
		for k := range s.Exception.ExceptionCode {
			if c, err := strconv.Atoi(k); err == nil {
				add(c)
			}
		}
	}
	sort.Ints(out)
	return out
}

// ExceptionTimes returns the active exception codes of a status with the
// time each was raised (unix seconds), 0 where the printer gives none.
func (s *Status) ExceptionTimes() map[int]int64 {
	out := map[int]int64{}
	for _, c := range s.MachineStatus.ExceptionStatus {
		out[c] = 0
	}
	if s.Exception != nil {
		for k, info := range s.Exception.ExceptionCode {
			if c, err := strconv.Atoi(k); err == nil {
				out[c] = info.Time
			}
		}
	}
	return out
}

// ExceptionWatch tells an exception that is raised from one that is merely
// still listed. The printer keeps listing an exception after the print it
// interrupted was resumed, so a listed code says nothing about now: what
// counts is the status in which a code appears, or comes with a newer time.
//
// The zero value is ready to use. It is not safe for concurrent use.
type ExceptionWatch struct {
	primed bool
	listed map[int]int64
}

// Observe takes the next status and returns the codes raised with it, in
// ascending order: those listed now that were not listed in the status
// before, or are listed with a later time. The first status raises nothing;
// it only says what is already listed.
func (w *ExceptionWatch) Observe(st *Status) []int {
	if st == nil {
		return nil
	}
	now := st.ExceptionTimes()
	var raised []int
	if w.primed {
		for c, t := range now {
			if was, ok := w.listed[c]; !ok || t > was {
				raised = append(raised, c)
			}
		}
		sort.Ints(raised)
	}
	w.primed, w.listed = true, now
	return raised
}

// Reset makes the next status the first again, as after a reconnect.
func (w *ExceptionWatch) Reset() { w.primed, w.listed = false, nil }
