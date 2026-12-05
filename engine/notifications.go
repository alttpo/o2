package engine

import (
	"sync"
	"time"

	"o2/interfaces"
)

// NotificationHistoryView is the view of a local player's notifications, which the web UI shows as "updates": the
// game's, and the engine's errors of loading or patching a ROM, which the UI shows even without a game.
const NotificationHistoryView = "game/notification/history"

// TimestampedNotification is json serializable
type TimestampedNotification struct {
	Timestamp string `json:"t"`
	Message   string `json:"m"`
}

// notificationHistoryLock serializes the changes to every notification history, which the game and the engine make
// from their own goroutines:
var notificationHistoryLock sync.Mutex

// AppendNotification appends a notification with the given timestamp to the notification history of vms and sends
// the history to the view.
func AppendNotification(vms interfaces.ViewModelContainer, timestamp, message string) {
	notificationHistoryLock.Lock()
	defer notificationHistoryLock.Unlock()

	var history []TimestampedNotification
	if v, ok := vms.GetViewModel(NotificationHistoryView); ok {
		history, _ = v.([]TimestampedNotification)
	}
	if history == nil {
		history = make([]TimestampedNotification, 0, 200)
	}
	history = append(history, TimestampedNotification{Timestamp: timestamp, Message: message})
	vms.NotifyView(NotificationHistoryView, history)
}

// ClearNotificationHistory empties the notification history of vms.
func ClearNotificationHistory(vms interfaces.ViewModelContainer) {
	notificationHistoryLock.Lock()
	defer notificationHistoryLock.Unlock()
	vms.NotifyView(NotificationHistoryView, make([]TimestampedNotification, 0, 200))
}

// ClientTimestamp is the timestamp of a notification this client makes at now, not timed by the server: "C" and the
// local time.
func ClientTimestamp(now time.Time) string {
	return string(now.AppendFormat([]byte{'C'}, "2006-01-02 15:04:05.000"))
}
