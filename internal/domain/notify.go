package domain

import "context"

// NotificationKind is what a notification is about. A notifier may choose how
// to show a notification by it, and shows one of a kind it does not know as
// plain text.
type NotificationKind string

// The kinds of notification. The zero value is a notification of no kind.
const (
	NotifyPrintStarted     NotificationKind = "print_started"
	NotifyPrintPaused      NotificationKind = "print_paused"
	NotifyPrintFinished    NotificationKind = "print_finished"
	NotifyPrintStopped     NotificationKind = "print_stopped"
	NotifyPrintFailed      NotificationKind = "print_failed"
	NotifyEmergencyStop    NotificationKind = "emergency_stop"
	NotifyPrinterException NotificationKind = "printer_exception"
	NotifySpoolSwitched    NotificationKind = "spool_switched"
	NotifySpoolNearlyEmpty NotificationKind = "spool_nearly_empty"
	NotifyPrintMilestone   NotificationKind = "print_time_milestone"
	NotifyMaintenanceDue   NotificationKind = "maintenance_due"
)

// Notification is one message for the people who run the printer.
type Notification struct {
	Kind     NotificationKind
	Title    string
	Message  string
	Priority int // 1-5, 5 the most urgent; 3 is default
	Tags     []string
	// Key dedupes the notification within a print job ("" = no dedupe).
	Key string
}

// Notifier delivers a notification.
type Notifier interface {
	// Notify sends n. An error wrapping ErrNotificationRejected is final;
	// any other failure may be worth another try.
	Notify(ctx context.Context, n Notification) error
}
