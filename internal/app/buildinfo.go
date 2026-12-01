package app

var (
	version     = "0.1.14-dev"
	buildDate   = "unknown"
	commitCount = "0"
	gitHash     = "source"
	gitMessage  = "source archive"
)

type BuildInfo struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	BuildDate   string `json:"buildDate"`
	CommitCount string `json:"commitCount"`
	GitHash     string `json:"gitHash"`
	GitMessage  string `json:"gitMessage"`
}

func Info() BuildInfo {
	return BuildInfo{Name: "gomirror", Version: version, BuildDate: buildDate, CommitCount: commitCount, GitHash: gitHash, GitMessage: gitMessage}
}
