package toolcontract

import "strings"

type RepoCommandScan struct {
	Detected, Satisfiable, RejectOnly  bool
	Family, Repo, Tag, HeadSHA, Target string
	PullRequest                        int
	Reason                             string
}

var scanRepoCommand = func(string) RepoCommandScan { return RepoCommandScan{} }

func RegisterRepoCommandScanner(scanner func(string) RepoCommandScan) {
	scanRepoCommand = scanner
}

func ScanB7CommandForLedger(argv []string, environment map[string]string) RepoCommandScan {
	if len(argv) == 0 {
		return RepoCommandScan{}
	}
	var parts []string
	for _, key := range []string{"GH_HOST", "GH_REPO"} {
		if value := environment[key]; value != "" {
			parts = append(parts, key+"="+value)
		}
	}
	parts = append(parts, argv...)
	return scanRepoCommand(strings.Join(parts, " "))
}
