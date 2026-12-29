package app

var (
	version     = "0.4.1"
	buildDate   = "dev"
	commitCount = "0"
	gitHash     = "unknown"
	gitMessage  = "source"
)

type BuildInfo struct {
	Version     string `json:"version"`
	BuildDate   string `json:"buildDate"`
	CommitCount string `json:"commitCount"`
	GitHash     string `json:"gitHash"`
	GitMessage  string `json:"gitMessage"`
}

func Info() BuildInfo { return BuildInfo{version, buildDate, commitCount, gitHash, gitMessage} }
