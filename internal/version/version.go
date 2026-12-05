// Package version holds build-time version metadata injected via -ldflags.
package version

import "runtime"

// Build metadata defaults; overridden at build time via -ldflags="-X ...".
var (
	Version     = "v0.1.0i"
	BuildNumber = "20"
	Commit      = "dev"
)

// Info describes the compiled binary identity and runtime target.
type Info struct {
	Version     string `json:"version"`
	BuildNumber string `json:"buildNumber"`
	Commit      string `json:"commit"`
	GoVersion   string `json:"goVersion"`
	OS          string `json:"os"`
	Arch        string `json:"arch"`
}

// Current returns the active build and runtime metadata.
func Current() Info {
	return Info{
		Version:     Version,
		BuildNumber: BuildNumber,
		Commit:      Commit,
		GoVersion:   runtime.Version(),
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
	}
}
