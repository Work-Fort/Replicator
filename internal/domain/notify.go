package domain

import "context"

// Notification is one message for the people who run the printer.
type Notification struct {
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
