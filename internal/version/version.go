// Package version reports the Redline build version.
package version

// Version is the Redline semantic version string. Keep in sync with releases.
const Version = "0.0.1-dev"

// String returns the formatted version.
func String() string { return "redline " + Version }
