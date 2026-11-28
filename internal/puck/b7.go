package puck

import (
	"regexp"
	"strings"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

type B7Scan struct {
	Detected, Satisfiable, RejectOnly  bool
	Family, Repo, Tag, HeadSHA, Target string
	PullRequest                        int
	Reason                             string
}

var shellCommands = regexp.MustCompile(`(?is)(?:^|[;&|]\s*|(?:bash|sh)\s+-c\s+['"]?)((?:[A-Z][A-Z0-9_]*=[^\s]+\s+)*(?:gh|git)[ \t]+[^"'\\\n]*(?:\n[^;&|]*)?)`)
var prIntent = regexp.MustCompile(`(?i)(?:merge|squash)[\s\S]{0,50}(?:\bpr\b|pull request|#\d+)|(?:合并)[\s\S]{0,20}(?:PR|拉取请求|#?\d+)`)
var tagIntent = regexp.MustCompile(`(?i)(?:tag|release)[\s\S]{0,40}(?:v?\d+(?:\.\d+)*|#\d+)|(?:打\s*tag|发布版本)[\s\S]{0,30}(?:v?\d+|\d+)`)

func ScanB7Prompt(prompt string) B7Scan {
	scan := B7Scan{}
	lower := strings.ToLower(prompt)
	if strings.Contains(lower, "eval ") {
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "unparseable"}
	}
	if strings.Contains(lower, "git merge ") && strings.Contains(lower, "git push ") {
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "implicit_repository"}
	}
	commands := extractB7Commands(prompt)
	for _, command := range commands {
		candidate := parseB7Command(command)
		if !candidate.Detected {
			continue
		}
		if scan.Detected {
			scan.Satisfiable = false
			return scan
		}
		scan = candidate
	}
	if scan.Detected {
		return scan
	}
	if prIntent.MatchString(prompt) {
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "natural_language"}
	}
	if tagIntent.MatchString(prompt) {
		return B7Scan{Detected: true, Family: "create_tag", Reason: "natural_language"}
	}
	return scan
}

func extractB7Commands(prompt string) []string {
	var commands []string
	for _, match := range shellCommands.FindAllStringSubmatch(prompt, -1) {
		if len(match) > 1 {
			commands = append(commands, strings.TrimSpace(match[1]))
		}
	}
	if strings.Contains(prompt, "$(`") || strings.Contains(prompt, "eval ") {
		for _, command := range commands {
			if strings.Contains(command, "$") || strings.Contains(command, "eval ") {
				return []string{command}
			}
		}
	}
	return commands
}

func parseB7Command(command string) B7Scan {
	if index := strings.Index(command, "gh "); index > 0 {
		command = command[index:]
	} else if index := strings.Index(command, "git "); index > 0 {
		command = command[index:]
	}
	lower := strings.ToLower(command)
	scan := B7Scan{}
	if strings.HasPrefix(lower, "gh ") {
		switch {
		case strings.HasPrefix(lower, "gh pr merge "):
			scan = B7Scan{Detected: true, Family: "squash_merge"}
			scan.Satisfiable = strings.Contains(lower, "--squash") && !strings.Contains(lower, "--admin") && !strings.Contains(lower, "--auto") && !strings.Contains(lower, "--merge") && !strings.Contains(lower, "--rebase")
			scan.HeadSHA = b7Argument(command, "--match-head-commit")
			scan.Satisfiable = scan.Satisfiable && toolcontract.ValidSHA(scan.HeadSHA)
			scan.Repo = normalizeB7Repo(b7ArgumentAny(command, "-R", "--repo"))
			if reference, err := toolcontract.NormalizeRepo(b7PRURL(command)); err == nil {
				scan.Repo, scan.PullRequest = reference.Repo, reference.PullRequest
			}
			if scan.PullRequest == 0 {
				scan.PullRequest = b7PRNumber(command)
			}
			scan.Satisfiable = scan.Satisfiable && scan.Repo != "" && scan.PullRequest > 0
		case strings.HasPrefix(lower, "gh release create "):
			scan = B7Scan{Detected: true, Family: "create_tag", Repo: normalizeB7Repo(b7ArgumentAny(command, "-R", "--repo")), Target: b7Argument(command, "--target")}
			scan.Tag = b7PositionalAfter(command, "create")
			scan.RejectOnly = strings.Contains(lower, "--attach") || b7HasReleaseAsset(command)
			scan.Satisfiable = scan.Repo != "" && toolcontract.ValidTag(scan.Tag) && toolcontract.ValidSHA(scan.Target) && !scan.RejectOnly
		case strings.HasPrefix(lower, "gh api "):
			scan = parseB7API(command)
		}
		return scan
	}
	if strings.HasPrefix(lower, "git push") {
		scan = B7Scan{Detected: true, Family: "squash_merge"}
		if strings.Contains(lower, "refs/tags/") || strings.Contains(lower, "--tags") || strings.Contains(lower, "--follow-tags") || b7LooksLikeTag(command) {
			scan.Family = "create_tag"
		}
		return scan
	}
	if strings.HasPrefix(lower, "git tag") && !strings.Contains(lower, "-l") && !strings.Contains(lower, "--list") {
		return B7Scan{Detected: true, Family: "create_tag"}
	}
	return scan
}

func parseB7API(command string) B7Scan {
	lower := strings.ToLower(command)
	scan := B7Scan{Detected: true}
	if strings.Contains(lower, "graphql") && (strings.Contains(lower, "mergepullrequest") || strings.Contains(lower, "enablepullrequestautomerge") || strings.Contains(lower, "mergebranch")) {
		scan.Family = "squash_merge"
		return scan
	}
	parts := strings.Fields(command)
	path := ""
	for _, part := range parts {
		if strings.HasPrefix(part, "repos/") {
			path = strings.Trim(part, "'\"")
			break
		}
	}
	segments := strings.Split(path, "/")
	if len(segments) >= 6 && segments[0] == "repos" && segments[3] == "pulls" && segments[5] == "merge" {
		scan.Family, scan.Repo = "squash_merge", strings.ToLower(segments[1]+"/"+segments[2])
		_, scan.Repo = scan.Repo, scan.Repo
		scan.PullRequest = b7Atoi(segments[4])
		scan.HeadSHA = b7FlagValue(command, "sha")
		scan.Satisfiable = strings.Contains(lower, "merge_method=squash") && toolcontract.ValidSHA(scan.HeadSHA) && scan.PullRequest > 0
		return scan
	}
	if strings.Contains(path, "/git/refs") || strings.Contains(path, "/git/tags") || strings.Contains(path, "/releases") {
		scan.Family = "create_tag"
		if len(segments) >= 3 {
			scan.Repo = strings.ToLower(segments[1] + "/" + segments[2])
		}
		scan.Target = b7FlagValue(command, "sha")
		scan.Tag = strings.TrimPrefix(b7FlagValue(command, "ref"), "refs/tags/")
		scan.Satisfiable = strings.Contains(lower, "-x post") && strings.HasSuffix(path, "/git/refs") && toolcontract.ValidTag(scan.Tag) && toolcontract.ValidSHA(scan.Target)
	}
	return scan
}

func normalizeB7Repo(raw string) string {
	if raw == "" {
		return ""
	}
	reference, err := toolcontract.NormalizeRepo(raw)
	if err != nil {
		return ""
	}
	return reference.Repo
}

func b7Argument(command, flag string) string { return b7ArgumentAny(command, flag) }
func b7ArgumentAny(command string, flags ...string) string {
	parts := strings.Fields(command)
	for index, part := range parts {
		for _, flag := range flags {
			if part == flag && index+1 < len(parts) {
				return strings.Trim(parts[index+1], "'\"")
			}
			if strings.HasPrefix(part, flag+"=") {
				return strings.Trim(strings.TrimPrefix(part, flag+"="), "'\"")
			}
		}
	}
	return ""
}

func b7FlagValue(command, name string) string {
	parts := strings.Fields(command)
	for _, part := range parts {
		if strings.HasPrefix(part, name+"=") {
			return strings.Trim(strings.TrimPrefix(part, name+"="), "'\"")
		}
	}
	return ""
}

func b7PRURL(command string) string {
	for _, part := range strings.Fields(command) {
		if strings.Contains(part, "/pull/") {
			return strings.Trim(part, "'\"")
		}
	}
	return ""
}

func b7PRNumber(command string) int {
	for _, part := range strings.Fields(command) {
		if number := b7Atoi(strings.TrimPrefix(strings.Trim(part, "'\""), "#")); number > 0 {
			return number
		}
	}
	return 0
}

func b7Atoi(value string) int {
	var number int
	for _, char := range value {
		if char < '0' || char > '9' {
			return 0
		}
		number = number*10 + int(char-'0')
	}
	return number
}

func b7PositionalAfter(command, marker string) string {
	parts := strings.Fields(command)
	for index, part := range parts {
		if part == marker && index+1 < len(parts) {
			return strings.Trim(parts[index+1], "'\"")
		}
	}
	return ""
}

func b7HasReleaseAsset(command string) bool {
	parts := strings.Fields(command)
	for index := 0; index < len(parts); index++ {
		if parts[index] != "create" || index+1 >= len(parts) {
			continue
		}
		for index = index + 2; index < len(parts); index++ {
			part := parts[index]
			if part == "-R" || part == "--repo" || part == "--target" || part == "--attach" {
				index++
				continue
			}
			if strings.HasPrefix(part, "-") {
				continue
			}
			return true
		}
	}
	return false
}

func b7LooksLikeTag(command string) bool {
	for _, part := range strings.Fields(command) {
		if strings.HasPrefix(part, "v") && strings.Contains(part, ".") {
			return true
		}
	}
	return false
}

func B7CardNotice(prompt string) string {
	if strings.Contains(strings.ToLower(prompt), "gh release create") {
		return "批准后将在 GitHub 上发布正式 release"
	}
	return "执行层检测到合并或打 tag"
}
