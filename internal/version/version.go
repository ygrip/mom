// Package version reports which build of mom is running.
package version

import "runtime/debug"

// released is set at link time by the release build:
// -ldflags "-X mom/internal/version.released=v1.2.3".
var released = ""

// developmentVersion is reported when a build carries no version information.
const developmentVersion = "dev"

// String returns the release tag this binary was built from, falling back to
// the version Go records for source builds.
func String() string {
	if released != "" {
		return released
	}
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" || info.Main.Version == "(devel)" {
		return developmentVersion
	}
	return info.Main.Version
}
