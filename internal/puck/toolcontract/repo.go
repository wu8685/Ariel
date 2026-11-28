package toolcontract

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type RepoReference struct {
	Repo        string
	PullRequest int
}

type RepoError struct {
	Code    string
	Message string
}

func (e *RepoError) Error() string { return e.Message }

func repoError(code, message string) error { return &RepoError{Code: code, Message: message} }

var (
	repoOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoNamePattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	shaPattern       = regexp.MustCompile(`^[A-Fa-f0-9]{40}$`)
	tagPattern       = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,128}$`)
)

func NormalizeRepo(raw string) (RepoReference, error) {
	input := strings.TrimSpace(raw)
	if input == "" {
		return RepoReference{}, repoError("INVALID_ARGUMENT", "repo is required")
	}
	if strings.ContainsAny(input, " \t\r\n") {
		return RepoReference{}, repoError("INVALID_ARGUMENT", "repo contains whitespace")
	}
	lower := strings.ToLower(input)
	host := "github.com"
	path := input
	switch {
	case strings.HasPrefix(lower, "git@") && strings.Contains(input, ":"):
		host, path, _ = strings.Cut(input[len("git@"):], ":")
		host = strings.ToLower(host)
	case strings.HasPrefix(lower, "http://"):
		return RepoReference{}, repoError("INVALID_ARGUMENT", "repo URL must use https")
	case strings.HasPrefix(lower, "ssh://"), strings.HasPrefix(lower, "https://"):
		parsed, err := url.Parse(input)
		if err != nil {
			return RepoReference{}, repoError("INVALID_ARGUMENT", "repo URL is invalid")
		}
		if parsed.User != nil {
			if _, password := parsed.User.Password(); password || parsed.User.Username() != "git" || parsed.Scheme != "ssh" {
				return RepoReference{}, repoError("INVALID_ARGUMENT", "repo URL must not contain user information")
			}
		}
		host = strings.ToLower(parsed.Hostname())
		path = strings.TrimPrefix(parsed.Path, "/")
	case strings.HasPrefix(lower, "github.com/"), strings.HasPrefix(lower, "www.github.com/"):
		parts := strings.SplitN(input, "/", 2)
		host, path = strings.ToLower(parts[0]), parts[1]
	case strings.Contains(strings.SplitN(input, "/", 2)[0], ".") && strings.Count(input, "/") >= 2:
		parts := strings.SplitN(input, "/", 2)
		host, path = strings.ToLower(parts[0]), parts[1]
	}
	if host != "github.com" && host != "www.github.com" {
		return RepoReference{}, repoError("REPO_HOST_UNSUPPORTED", "only github.com repositories are supported")
	}
	path = strings.SplitN(strings.SplitN(path, "#", 2)[0], "?", 2)[0]
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 && len(parts) < 4 {
		return RepoReference{}, repoError("INVALID_ARGUMENT", "repo must be owner/name or a GitHub repository URL")
	}
	owner, name := parts[0], parts[1]
	if !repoOwnerPattern.MatchString(owner) || !repoNamePattern.MatchString(name) || name == "." || name == ".." || strings.Contains(name, "..") {
		return RepoReference{}, repoError("INVALID_ARGUMENT", "repository owner or name is invalid")
	}
	result := RepoReference{Repo: strings.ToLower(owner + "/" + name)}
	if len(parts) == 2 {
		return result, nil
	}
	if len(parts) < 4 || parts[2] != "pull" {
		return RepoReference{}, repoError("INVALID_ARGUMENT", "unsupported repository path")
	}
	number, err := strconv.Atoi(parts[3])
	if err != nil || number <= 0 || fmt.Sprintf("%d", number) != parts[3] {
		return RepoReference{}, repoError("INVALID_ARGUMENT", "pull request must be a positive integer")
	}
	result.PullRequest = number
	return result, nil
}

func NormalizeRepoAction(raw string) (string, error) {
	action := strings.ToLower(strings.TrimSpace(raw))
	action = strings.NewReplacer(" ", "_", "-", "_").Replace(action)
	switch action {
	case "squash_merge":
		return "repo:squash_merge", nil
	case "create_tag":
		return "repo:create_tag", nil
	}
	for _, alias := range []string{"merge", "merge_pr", "merge_pull_request", "pr_merge", "gh_pr_merge", "squash", "rebase_merge", "rebase", "tag", "git_tag", "push_tag", "release", "create_release", "gh_release_create"} {
		if action == alias {
			return "", repoError("REPO_ACTION_UNSUPPORTED", "use squash_merge or create_tag instead of "+action)
		}
	}
	return "", nil
}

func ValidSHA(value string) bool { return shaPattern.MatchString(value) }

func ValidTag(value string) bool {
	return tagPattern.MatchString(value) && !strings.HasPrefix(value, "-") && !strings.HasPrefix(value, "/") && !strings.Contains(value, "..")
}
