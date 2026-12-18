//go:build !windows

package uia

// newPlatformSource returns the unsupported source on non-Windows platforms.
func newPlatformSource() TreeSource { return unsupportedSource{} }

var _ TreeSource = unsupportedSource{}
