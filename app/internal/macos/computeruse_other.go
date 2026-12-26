//go:build !darwin

package macos

import "errors"

var errComputerUseUnsupported = errors.New("macos: computer use is only supported on darwin")

// ResolveTargetAppPID is only supported on darwin.
func ResolveTargetAppPID(appOrBundleOrPID string) (pid int, bundleID string, appName string, err error) {
	return 0, "", "", errComputerUseUnsupported
}

// InspectAppAX is only supported on darwin.
func InspectAppAX(appOrBundleOrPID string, maxDepth int) (AXSnapshot, error) {
	return AXSnapshot{}, errComputerUseUnsupported
}

// InspectDiff is only supported on darwin.
func InspectDiff(appOrBundleOrPID string, maxDepth int, baseSnapshotID string, forceFull bool) (AXSnapshot, error) {
	return AXSnapshot{}, errComputerUseUnsupported
}

// PerformBackgroundAction is only supported on darwin.
func PerformBackgroundAction(appOrBundleOrPID string, act BackgroundAction) (ActionOutcome, error) {
	return ActionOutcome{Delivery: DeliveryFailed}, errComputerUseUnsupported
}

// CaptureAppWindow1280 is only supported on darwin.
func CaptureAppWindow1280(appOrBundleOrPID string) (pngBytes []byte, width int, height int, err error) {
	return nil, 0, 0, errComputerUseUnsupported
}
