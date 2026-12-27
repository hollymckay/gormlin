package objects

import "sync"

// All artifact stores in the process can publish references to the same object.
var retention sync.RWMutex

// HoldPublication protects an object from before insertion until its manifest is published.
func HoldPublication() (release func()) {
	retention.RLock()
	return retention.RUnlock
}

// TryHoldDeletion excludes publishers from the reference check through removal, or returns nil if busy.
func TryHoldDeletion() (release func()) {
	if !retention.TryLock() {
		return nil
	}
	return retention.Unlock
}
