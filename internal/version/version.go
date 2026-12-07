// Package version holds build information set through -ldflags.
package version

import "fmt"

// Set at build time with -ldflags "-X github.com/johnbuluba/rreading-glasses-proxy/internal/version.Version=...".
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// ProjectURL is the public home of the project.
const ProjectURL = "https://github.com/johnbuluba/rreading-glasses-proxy"

// UserAgent is the default User-Agent sent to the public fallback instance.
func UserAgent() string {
	return fmt.Sprintf("rreading-glasses-proxy/%s (+%s)", Version, ProjectURL)
}

// String describes the build.
func String() string {
	return fmt.Sprintf("rreading-glasses-proxy %s (commit %s, built %s)", Version, Commit, Date)
}
