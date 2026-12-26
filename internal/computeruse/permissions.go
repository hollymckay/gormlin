package computeruse

// PermissionsFlag is the helper mode that prints the operating-system permissions computer use
// holds, as one decimal number of permission bits, and exits. Gormlin runs it as a fresh child
// because macOS answers a long-running process from what it held when it started.
const PermissionsFlag = "--computer-use-permissions"

// ListScreenRecording, after PermissionsFlag, also makes macOS list Gormlin under Screen Recording.
const ListScreenRecording = "list-screen-recording"

// PermissionAnswer keeps "Not now" from the permissions window across starts.
type PermissionAnswer interface {
	Declined() bool
	Decline()
}

// Permission bits, one per row of the macOS permissions window.
const (
	PermScreenRecording = 1
	PermAccessibility   = 2
	PermInputMonitoring = 4
	permAll             = PermScreenRecording | PermAccessibility | PermInputMonitoring
)
