package config

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// QueueClient is a caller that may use the print queues of some printers.
type QueueClient struct {
	Name                  string
	Token                 Secret
	Permissions, Printers []string
}

// QueueClients are the configured queue clients, by name.
func QueueClients() []QueueClient {
	var out []QueueClient
	for _, name := range K.MapKeys(KeyQueueClients) {
		key := KeyQueueClients + "." + name
		out = append(out, QueueClient{
			Name: name, Token: NewSecret(K.String(key + ".token")),
			Permissions: stringList(key + ".permissions"), Printers: stringList(key + ".printers"),
		})
	}
	return out
}

// NewJobID returns a new random print job ID.
func NewJobID() string { return "pjob_" + uuid.NewString() }

// NewAttemptID returns a new random ID of one start.
func NewAttemptID() string { return "attempt_" + uuid.NewString() }

// NewBridgeSessionID returns a new random ID of one connection of a bridge.
func NewBridgeSessionID() string { return "ws_" + uuid.NewString() }

// NewCommandID returns a new random ID of one command to a bridge.
func NewCommandID() string { return "cmd_" + uuid.NewString() }

// Actuation reports whether the print queue may move the live printer. It is
// off unless it is set.
func Actuation() (bool, error) {
	if !K.Exists(KeyActuationEnable) {
		return false, nil
	}
	on, err := strconv.ParseBool(strings.TrimSpace(K.String(KeyActuationEnable)))
	if err != nil {
		return false, fmt.Errorf("%s: %q is not true or false", KeyActuationEnable, K.String(KeyActuationEnable))
	}
	return on, nil
}
