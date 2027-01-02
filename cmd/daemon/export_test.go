// SPDX-License-Identifier: Apache-2.0

package daemon

// For the tests that run the daemon as the command, which are outside the package: the
// command imports it.
var (
	Databases = databases
	GuardDisk = guardDisk
	CloudS3   = cloudS3
)
