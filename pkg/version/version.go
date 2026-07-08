package version

import "fmt"

// Version is the current WALtch version. It is overridden at build time via -ldflags.
var Version = "0.1.0"

// BuildCommit is the git commit hash. Overridden at build time.
var BuildCommit = "unknown"

// BuildTime is the build timestamp. Overridden at build time.
var BuildTime = "unknown"

// String returns a human-readable version string.
func String() string {
	return fmt.Sprintf("waltch version %s (commit=%s built=%s)", Version, BuildCommit, BuildTime)
}
