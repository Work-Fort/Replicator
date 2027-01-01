package cc2

import (
	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

func telemetryOf(st *domain.Status) *replicatorv1.Telemetry {
	return driver.TelemetryProto(domain.TelemetryOf(st))
}
