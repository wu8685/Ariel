package puck

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

type B7Scan struct {
	Detected, Satisfiable, RejectOnly  bool
	Family, Repo, Tag, HeadSHA, Target string
	PullRequest                        int
	Reason                             string
}

var (
	prIntent  = regexp.MustCompile(`(?i)(?:merge|squash)[\s\S]{0,50}(?:\bpr\b|pull request|#\d+)|(?:合并)[\s\S]{0,20}(?:PR|拉取请求|#?\d+)`)
	tagIntent = regexp.MustCompile(`(?i)(?:tag|release)[\s\S]{0,40}(?:v?\d+(?:\.\d+)*|#\d+)|(?:打\s*tag|发布版本)[\s\S]{0,30}(?:v?\d+|\d+)`)
)

type shellToken struct {
	text         string
	variable     bool
	substitution bool
}

func ScanB7Prompt(prompt string) B7Scan {
	commands, unparseable := shellCommandsForB7(prompt)
	if unparseable {
		if b7PotentialCommandText(prompt) || b7PotentialSubstitutedTool(prompt) {
			return B7Scan{Detected: true, Family: "squash_merge", Reason: "unparseable"}
		}
	}
	if strings.Contains(prompt, "<<") && b7PotentialCommandText(prompt) {
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "here_document"}
	}
	var scans []B7Scan
	mergeBeforePush := false
	commandSubstitution := false
	for _, command := range commands {
		commandHasSubstitution := false
		commandHasVariable := false
		for _, part := range command {
			commandSubstitution = commandSubstitution || part.substitution
			commandHasSubstitution = commandHasSubstitution || part.substitution
			commandHasVariable = commandHasVariable || part.variable
		}
		candidate := parseB7Command(command)
		if !candidate.Detected {
			if commandHasVariable && b7CommandHasMutationShape(command) {
				return B7Scan{Detected: true, Family: "squash_merge", Reason: "command_substitution"}
			}
			continue
		}
		if candidate.Reason == "git_merge" {
			mergeBeforePush = true
			continue
		}
		if candidate.Reason == "implicit_repository" && mergeBeforePush {
			candidate.Reason = "merge_then_push"
		}
		if commandHasSubstitution {
			candidate.Satisfiable = false
			candidate.Reason = "command_substitution"
			scans = append(scans, candidate)
			continue
		}
		candidate.Reason = ""
		scans = append(scans, candidate)
	}
	if len(scans) > 1 {
		scan := scans[0]
		for _, candidate := range scans[1:] {
			scan.RejectOnly = scan.RejectOnly || candidate.RejectOnly
		}
		scan.Satisfiable = false
		scan.Reason = "multiple_commands"
		return scan
	}
	if len(scans) == 1 {
		if commandSubstitution {
			scans[0].Satisfiable = false
			scans[0].Reason = "command_substitution"
		}
		return scans[0]
	}
	if b7PrintedToolTextOnly(commands) {
		return B7Scan{}
	}
	if prIntent.MatchString(prompt) {
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "natural_language"}
	}
	if tagIntent.MatchString(prompt) {
		return B7Scan{Detected: true, Family: "create_tag", Reason: "natural_language"}
	}
	return B7Scan{}
}

func b7PrintedToolTextOnly(commands [][]shellToken) bool {
	printed := false
	for _, command := range commands {
		if parseB7Command(command).Detected {
			return false
		}
		if !b7CommandHasMutationShape(command) {
			continue
		}
		if !commandIntroducerDisallowsTrimming(command) && !shellCommandsPrintLiteralB7Text(command) {
			return false
		}
		printed = true
	}
	return printed
}

func shellCommandsPrintLiteralB7Text(command []shellToken) bool {
	if len(command) < 3 || !commandIntroducerDisallowsTrimming(command) {
		return false
	}
	for index := 1; index+1 < len(command); index++ {
		if command[index].text == "pr" && command[index+1].text == "merge" || command[index].text == "release" && command[index+1].text == "create" {
			return true
		}
	}
	return false
}

func b7CommandHasMutationShape(command []shellToken) bool {
	for index := 0; index < len(command); index++ {
		if command[index].text == "pr" && index+1 < len(command) && command[index+1].text == "merge" || command[index].text == "release" && index+1 < len(command) && command[index+1].text == "create" || command[index].text == "push" || command[index].text == "merge" {
			return true
		}
	}
	return false
}

func b7PotentialCommandText(prompt string) bool {
	for _, field := range strings.FieldsFunc(strings.ToLower(prompt), func(char rune) bool {
		return !unicode.IsLetter(char) && !unicode.IsDigit(char) && char != '-' && char != '_' && char != '/'
	}) {
		if field == "gh" || field == "git" || strings.HasSuffix(field, "/gh") || strings.HasSuffix(field, "/git") {
			return true
		}
	}
	return false
}

func b7PotentialSubstitutedTool(prompt string) bool {
	lower := strings.ToLower(prompt)
	for _, pattern := range []string{"pr merge", "release create", " push ", " merge ", " tag "} {
		position := strings.Index(lower, pattern)
		if position < 0 {
			continue
		}
		prefix := lower[:position]
		substitution := strings.LastIndex(prefix, "$(")
		backtick := strings.LastIndex(prefix, "`")
		if backtick > substitution {
			substitution = backtick
		}
		if substitution >= 0 && strings.TrimSpace(prefix[:substitution]) == "" && (strings.Contains(prefix[substitution:], "gh") || strings.Contains(prefix[substitution:], "git")) {
			return true
		}
	}
	return false
}

func shellCommandsForB7(input string) ([][]shellToken, bool) {
	var commands [][]shellToken
	var current []shellToken
	var token strings.Builder
	substitution := false
	variable := false
	quote := rune(0)
	escaped := false
	var commandWords []string
	var hereDelimiter string
	var hereBody strings.Builder
	flushToken := func() {
		if token.Len() == 0 {
			return
		}
		current = append(current, shellToken{text: token.String(), variable: variable, substitution: substitution})
		commandWords = append(commandWords, token.String())
		token.Reset()
		variable = false
		substitution = false
	}
	flushCommand := func() {
		flushToken()
		if len(current) != 0 {
			commands = append(commands, current)
		}
		current = nil
		commandWords = nil
	}
	runes := []rune(input)
	for index := 0; index < len(runes); index++ {
		char := runes[index]
		if hereDelimiter != "" {
			if char == '\n' {
				line := hereBody.String()
				hereBody.Reset()
				if strings.TrimSuffix(line, "\r") == hereDelimiter {
					if strings.Contains(hereBody.String(), "$(") || strings.Contains(hereBody.String(), "`") {
						return nil, true
					}
					hereDelimiter = ""
					continue
				}
				nested, bad := shellCommandsForB7(line)
				if bad {
					return nil, true
				}
				commands = append(commands, nested...)
				continue
			}
			hereBody.WriteRune(char)
			continue
		}
		if escaped {
			if char != '\n' {
				token.WriteRune(char)
			}
			escaped = false
			continue
		}
		if quote != '\'' && (char == '`' || quote == '"' && char == '$' && index+1 < len(runes) && runes[index+1] == '(') {
			return nil, true
		}
		if quote != 0 {
			if char == quote {
				quote = 0
				continue
			}
			if char == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if char == '$' {
				variable = true
			}
			token.WriteRune(char)
			continue
		}
		switch char {
		case '\'', '"', '`':
			quote = char
			if char == '`' {
				variable = true
				substitution = true
			}
		case '\\':
			escaped = true
		case '$':
			variable = true
			substitution = true
			if index+1 < len(runes) && runes[index+1] == '(' {
				if index+2 < len(runes) && runes[index+2] == '(' {
					index++
					token.WriteString("$((")
				} else {
					depth := 1
					var nested strings.Builder
					index++
					for index++; index < len(runes) && depth > 0; index++ {
						if runes[index] == '(' {
							depth++
						} else if runes[index] == ')' {
							depth--
							if depth == 0 {
								break
							}
						}
						nested.WriteRune(runes[index])
					}
					if depth != 0 {
						return nil, true
					}
					nestedCommands, bad := shellCommandsForB7(nested.String())
					if bad {
						return nil, true
					}
					for _, nestedCommand := range nestedCommands {
						for partIndex := range nestedCommand {
							nestedCommand[partIndex].substitution = true
						}
					}
					commands = append(commands, nestedCommands...)
					continue
				}
			}
			token.WriteRune(char)
		case ' ', '\t', '\r':
			flushToken()
		case '\n', ';', '&', '|':
			flushToken()
			if char == '&' || char == '|' {
				if index+1 < len(runes) && runes[index+1] == char {
					index++
				} else if char == '&' {
					token.WriteRune(char)
					continue
				}
			}
			flushCommand()
		case '<':
			if index+2 < len(runes) && runes[index+1] == '<' && (runes[index+2] == '-' || unicode.IsSpace(runes[index+2]) || unicode.IsLetter(runes[index+2]) || unicode.IsDigit(runes[index+2]) || runes[index+2] == '\'' || runes[index+2] == '"') {
				flushToken()
				index += 2
				for index < len(runes) && unicode.IsSpace(runes[index]) && runes[index] != '\n' {
					index++
				}
				var delimiter strings.Builder
				for ; index < len(runes) && runes[index] != '\n'; index++ {
					if unicode.IsSpace(runes[index]) {
						break
					}
					delimiter.WriteRune(runes[index])
				}
				hereDelimiter = strings.Trim(delimiter.String(), "'\"")
				hereBody.Reset()
			} else {
				token.WriteRune(char)
			}
		default:
			token.WriteRune(char)
		}
	}
	if escaped || quote != 0 {
		return nil, true
	}
	flushCommand()
	var expanded [][]shellToken
	for _, command := range commands {
		if len(command) == 0 {
			continue
		}
		command = trimB7InstructionPrefix(command)
		if b7PotentialCommand(command) {
			for _, part := range command {
				if part.variable || strings.EqualFold(part.text, "eval") {
					return nil, true
				}
			}
		}
		if len(command) >= 3 && (command[0].text == "bash" || command[0].text == "sh") && command[1].text == "-c" {
			nested, bad := shellCommandsForB7(command[2].text)
			if bad {
				return nil, true
			}
			expanded = append(expanded, nested...)
			continue
		}
		expanded = append(expanded, command)
	}
	return expanded, false
}

func trimB7InstructionPrefix(command []shellToken) []shellToken {
	if parseB7Command(command).Detected {
		return command
	}
	if commandIntroducerDisallowsTrimming(command) || shellCommandsPrintLiteralB7Text(command) {
		return command
	}
	for index, part := range command {
		if index > 0 && b7CommandHasDetectedMutation(command[index:]) {
			return trimB7InstructionSuffix(command[index:])
		}
		if separator := strings.LastIndexAny(part.text, "：:，,；;。！!？?（("); separator >= 0 {
			_, size := utf8.DecodeRuneInString(part.text[separator:])
			tail := part.text[separator+size:]
			if tail == "" {
				continue
			}
			candidate := append([]shellToken{{text: tail, variable: part.variable, substitution: part.substitution}}, command[index+1:]...)
			if b7CommandHasDetectedMutation(candidate) {
				return trimB7InstructionSuffix(candidate)
			}
		}
	}
	return command
}

func commandIntroducerDisallowsTrimming(command []shellToken) bool {
	if len(command) == 0 {
		return false
	}
	switch command[0].text {
	case "echo", "printf", "print", "cat":
		return true
	case "bash", "sh":
		return len(command) >= 2 && command[1].text == "-c"
	}
	return false
}

func b7CommandHasDetectedMutation(command []shellToken) bool {
	return parseB7Command(command).Detected
}

func trimB7InstructionSuffix(command []shellToken) []shellToken {
	for index := 1; index+1 < len(command); index++ {
		if !strings.HasSuffix(command[index].text, ".") || !b7EnglishInstructionSuffix(command[index+1:]) {
			continue
		}
		candidate := append([]shellToken(nil), command[:index+1]...)
		candidate[index].text = strings.TrimSuffix(candidate[index].text, ".")
		if parseB7Command(candidate).Satisfiable {
			return candidate
		}
	}
	return command
}

func b7EnglishInstructionSuffix(command []shellToken) bool {
	if len(command) < 2 {
		return false
	}
	first, second := strings.ToLower(command[0].text), strings.ToLower(command[1].text)
	return first == "do" && second == "not" || first == "empty" && second == "output" || first == "please"
}

func b7PotentialCommand(command []shellToken) bool {
	for _, part := range command {
		if b7Executable(part.text) != "" || strings.Contains(strings.ToLower(part.text), "gh pr merge") || strings.Contains(strings.ToLower(part.text), "gh release create") {
			return true
		}
	}
	return false
}

func b7EnvironmentAssignment(value string) bool {
	name, _, found := strings.Cut(value, "=")
	if !found || name == "" {
		return false
	}
	for index, char := range name {
		if !(char == '_' || unicode.IsLetter(char) || index > 0 && unicode.IsDigit(char)) {
			return false
		}
	}
	return true
}

func parseB7Command(command []shellToken) B7Scan {
	if len(command) == 0 {
		return B7Scan{}
	}
	environment := map[string]string{}
	for len(command) > 0 && b7EnvironmentAssignment(command[0].text) {
		name, value, _ := strings.Cut(command[0].text, "=")
		environment[name] = value
		command = command[1:]
	}
	if len(command) == 0 {
		return B7Scan{}
	}
	parts := make([]string, 0, len(command))
	for _, part := range command {
		parts = append(parts, part.text)
	}
	remaining, _, _, ok := stripB7CommandPrefix(parts)
	if ok {
		command = command[len(command)-len(remaining):]
	}
	dynamic := false
	for _, part := range command {
		dynamic = dynamic || part.variable || part.substitution
	}
	if host := environment["GH_HOST"]; host != "" && !strings.EqualFold(host, "github.com") && !strings.EqualFold(host, "www.github.com") {
		for _, part := range command {
			if b7Executable(part.text) != "" {
				return B7Scan{Detected: true, Family: "squash_merge", Reason: "unsupported_host"}
			}
		}
	}
	args := make([]string, 0, len(command))
	for _, part := range command {
		args = append(args, part.text)
	}
	executable := b7Executable(args[0])
	if dynamic && executable != "" {
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "command_substitution"}
	}
	switch executable {
	case "gh":
		if host := b7Flag(args, "--hostname"); host != "" && !strings.EqualFold(host, "github.com") && !strings.EqualFold(host, "www.github.com") {
			return B7Scan{Detected: true, Family: "squash_merge", Reason: "unsupported_host"}
		}
		scan := parseB7GH(args, environment)
		if b7Has(args, "--hostname") {
			scan.Satisfiable = false
		}
		return scan
	case "git":
		gitArgs, ok := stripB7GitGlobalOptions(args)
		if !ok {
			return B7Scan{Detected: true, Family: "squash_merge", Reason: "unparseable"}
		}
		return parseB7Git(gitArgs)
	default:
		return B7Scan{}
	}
}

func b7Executable(value string) string {
	base := value
	if slash := strings.LastIndex(base, "/"); slash >= 0 {
		base = base[slash+1:]
	}
	if base == "gh" || base == "git" {
		return base
	}
	return ""
}

func stripB7CommandPrefix(args []string) ([]string, string, bool, bool) {
	if len(args) == 0 {
		return args, "", false, false
	}
	if executable := b7Executable(args[0]); executable != "" {
		return args, executable, false, true
	}
	switch args[0] {
	case "command":
		index := 1
		for index < len(args) && (args[index] == "-p" || args[index] == "-v" || args[index] == "-V" || args[index] == "--") {
			index++
		}
		if index < len(args) {
			return args[index:], b7Executable(args[index]), false, true
		}
	case "env":
		index := 1
		for index < len(args) {
			if args[index] == "--" {
				index++
				break
			}
			if args[index] == "-u" || args[index] == "--unset" || args[index] == "-C" || args[index] == "--chdir" {
				index += 2
				continue
			}
			if strings.HasPrefix(args[index], "-") || b7EnvironmentAssignment(args[index]) {
				index++
				continue
			}
			break
		}
		if index < len(args) {
			return args[index:], b7Executable(args[index]), false, true
		}
	case "sudo":
		index := 1
		for index < len(args) && (args[index] == "-n" || args[index] == "-H" || args[index] == "-E" || args[index] == "--") {
			index++
		}
		if index < len(args) {
			return args[index:], b7Executable(args[index]), false, true
		}
	}
	return args, "", false, false
}

func stripB7GitGlobalOptions(args []string) ([]string, bool) {
	if len(args) == 0 || b7Executable(args[0]) != "git" {
		return args, false
	}
	stripped := []string{args[0]}
	for index := 1; index < len(args); {
		arg := args[index]
		if arg == "--" {
			return nil, false
		}
		if arg == "-C" || arg == "-c" || arg == "--git-dir" || arg == "--work-tree" || arg == "--namespace" || arg == "--exec-path" || arg == "--config-env" {
			if index+1 >= len(args) {
				return nil, false
			}
			index += 2
			continue
		}
		if strings.HasPrefix(arg, "--git-dir=") || strings.HasPrefix(arg, "--work-tree=") || strings.HasPrefix(arg, "--namespace=") || strings.HasPrefix(arg, "--exec-path=") || strings.HasPrefix(arg, "--config-env=") {
			index++
			continue
		}
		stripped = append(stripped, args[index:]...)
		return stripped, true
	}
	return stripped, true
}

func parseB7GH(args []string, environment map[string]string) B7Scan {
	if len(args) < 2 {
		return B7Scan{}
	}
	environmentRepo := environment["GH_REPO"]
	if args[1] == "pr" && len(args) >= 3 && args[2] == "merge" {
		scan := B7Scan{Detected: true, Family: "squash_merge"}
		positionals := b7Positionals(args[3:], map[string]bool{"-R": true, "--repo": true, "--match-head-commit": true, "--hostname": true, "--subject": true, "--body": true, "--body-file": true, "--author-email": true})
		if len(positionals) != 1 {
			return scan
		}
		if reference, err := toolcontract.NormalizeRepo(positionals[0]); err == nil && reference.PullRequest > 0 {
			scan.Repo, scan.PullRequest = reference.Repo, reference.PullRequest
		} else {
			scan.PullRequest, _ = strconv.Atoi(positionals[0])
		}
		repoFlag := b7Flag(args[3:], "-R", "--repo")
		if repoFlag == "" {
			repoFlag = environmentRepo
		}
		flagRepo := ""
		if repoFlag != "" {
			reference, err := toolcontract.NormalizeRepo(repoFlag)
			if err != nil {
				scan.Reason = b7RepositoryErrorCode(repoFlag)
			} else if reference.PullRequest != 0 {
				scan.Reason = "invalid_repository"
			} else {
				flagRepo = reference.Repo
			}
		}
		if scan.Repo != "" && flagRepo != "" && scan.Repo != flagRepo {
			scan.Reason = "conflicting_repository"
			scan.Satisfiable = false
		} else if scan.Repo == "" {
			scan.Repo = flagRepo
		}
		scan.HeadSHA = strings.ToLower(b7Flag(args, "--match-head-commit"))
		scan.Satisfiable = scan.Reason == "" && !b7RepeatedFlag(args, "-R", "--repo") && !b7RepeatedFlag(args, "--match-head-commit") && b7Has(args, "--squash") && !b7Has(args, "--admin", "--auto", "--merge", "--rebase", "--hostname") && toolcontract.ValidSHA(scan.HeadSHA) && scan.Repo != "" && scan.PullRequest > 0 && b7EnvironmentMatchesRepo(environment, scan.Repo)
		return scan
	}
	if args[1] == "release" && len(args) >= 3 && args[2] == "create" {
		scan := B7Scan{Detected: true, Family: "create_tag", Target: strings.ToLower(b7Flag(args, "--target"))}
		repoFlag := b7Flag(args[3:], "-R", "--repo")
		if repoFlag == "" {
			repoFlag = environmentRepo
		}
		scan.Repo = normalizeB7Repo(repoFlag)
		if repoFlag != "" && scan.Repo == "" {
			scan.Reason = b7RepositoryErrorCode(repoFlag)
		}
		positional := b7Positionals(args[3:], map[string]bool{"-R": true, "--repo": true, "--target": true, "--notes": true, "-n": true, "--title": true, "-t": true, "--notes-file": true, "-F": true, "--notes-start-tag": true, "--discussion-category": true, "--attach": true})
		if len(positional) > 0 {
			scan.Tag = positional[0]
		}
		scan.RejectOnly = len(positional) > 1 || b7Has(args, "--attach") || b7Flag(args, "--attach") != ""
		allowedFlags := true
		for _, arg := range args[3:] {
			if strings.HasPrefix(arg, "-") && arg != "-R" && arg != "--repo" && arg != "--target" && !strings.HasPrefix(arg, "--repo=") && !strings.HasPrefix(arg, "--target=") {
				allowedFlags = false
				break
			}
		}
		scan.Satisfiable = scan.Reason == "" && allowedFlags && !b7RepeatedFlag(args, "-R", "--repo") && !b7RepeatedFlag(args, "--target") && scan.Repo != "" && toolcontract.ValidTag(scan.Tag) && toolcontract.ValidSHA(scan.Target) && !scan.RejectOnly && b7EnvironmentMatchesRepo(environment, scan.Repo)
		return scan
	}
	if args[1] == "api" {
		scan := parseB7API(args)
		if scan.Detected && environmentRepo != "" && (scan.Repo == "" || normalizeB7Repo(environmentRepo) != scan.Repo) {
			scan.Satisfiable = false
			scan.Reason = "conflicting_repository"
		}
		return scan
	}
	return B7Scan{}
}

func parseB7API(args []string) B7Scan {
	scan := B7Scan{Detected: true}
	joined := strings.ToLower(strings.Join(args, " "))
	if b7Has(args, "graphql") && (strings.Contains(joined, "mergepullrequest") || strings.Contains(joined, "enablepullrequestautomerge") || strings.Contains(joined, "mergebranch")) {
		scan.Family = "squash_merge"
		return scan
	}
	path := ""
	for _, arg := range args[2:] {
		if strings.HasPrefix(arg, "repos/") {
			path = arg
			break
		}
	}
	segments := strings.Split(path, "/")
	if len(segments) == 6 && segments[0] == "repos" && segments[3] == "pulls" && segments[5] == "merge" {
		scan.Family, scan.Repo = "squash_merge", normalizeB7Repo(segments[1]+"/"+segments[2])
		scan.PullRequest, _ = strconv.Atoi(segments[4])
		scan.HeadSHA = strings.ToLower(b7Field(args, "sha"))
		scan.Satisfiable = scan.Repo != "" && scan.PullRequest > 0 && b7Method(args) == "PUT" && b7Field(args, "merge_method") == "squash" && toolcontract.ValidSHA(scan.HeadSHA)
		return scan
	}
	if b7Method(args) == "POST" && (strings.HasSuffix(path, "/git/refs") || strings.HasSuffix(path, "/git/tags") || strings.HasSuffix(path, "/releases")) {
		scan.Family = "create_tag"
		if len(segments) >= 3 {
			scan.Repo = normalizeB7Repo(segments[1] + "/" + segments[2])
		}
		scan.Target = strings.ToLower(b7Field(args, "sha"))
		ref := b7Field(args, "ref")
		scan.Tag = strings.TrimPrefix(ref, "refs/tags/")
		scan.Satisfiable = strings.HasSuffix(path, "/git/refs") && strings.HasPrefix(ref, "refs/tags/") && scan.Repo != "" && toolcontract.ValidTag(scan.Tag) && toolcontract.ValidSHA(scan.Target)
		return scan
	}
	return B7Scan{}
}

func parseB7Git(args []string) B7Scan {
	if len(args) < 2 {
		return B7Scan{}
	}
	switch args[1] {
	case "merge":
		return B7Scan{Detected: true, Family: "squash_merge", Reason: "git_merge"}
	case "tag":
		if b7Has(args, "-l", "--list", "-d", "--delete") {
			return B7Scan{}
		}
		return B7Scan{Detected: true, Family: "create_tag", Reason: "implicit_repository"}
	case "push":
		scan := B7Scan{Detected: true, Family: "squash_merge", Reason: "implicit_repository"}
		if b7Has(args, "--all", "--mirror") {
			return scan
		}
		for _, arg := range args[2:] {
			if strings.HasPrefix(arg, "-") {
				continue
			}
			if strings.Contains(arg, "refs/tags/") {
				scan.Family = "create_tag"
			}
			if strings.HasPrefix(arg, "v") && strings.Contains(arg, ".") {
				scan.Family = "create_tag"
			}
		}
		if b7Has(args, "--tags", "--follow-tags") {
			scan.Family = "create_tag"
		}
		return scan
	default:
		return B7Scan{}
	}
}

func b7Positionals(args []string, valueFlags map[string]bool) []string {
	var result []string
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if strings.HasPrefix(arg, "-") {
			if !strings.Contains(arg, "=") && valueFlags[arg] {
				index++
			}
			continue
		}
		result = append(result, arg)
	}
	return result
}

func b7RepositoryErrorCode(raw string) string {
	if _, err := toolcontract.NormalizeRepo(raw); err != nil {
		if repositoryError, ok := err.(*toolcontract.RepoError); ok && repositoryError.Code == "REPO_HOST_UNSUPPORTED" {
			return "unsupported_host"
		}
	}
	return "invalid_repository"
}

func b7EnvironmentMatchesRepo(environment map[string]string, repo string) bool {
	value := environment["GH_REPO"]
	return value == "" || normalizeB7Repo(value) == repo
}

func b7Has(args []string, values ...string) bool {
	for _, arg := range args {
		for _, value := range values {
			if arg == value || strings.HasPrefix(arg, value+"=") {
				return true
			}
		}
	}
	return false
}

func b7Flag(args []string, flags ...string) string {
	for index, arg := range args {
		for _, flag := range flags {
			if arg == flag && index+1 < len(args) {
				return args[index+1]
			}
			if strings.HasPrefix(arg, flag+"=") {
				return strings.TrimPrefix(arg, flag+"=")
			}
		}
	}
	return ""
}

func b7RepeatedFlag(args []string, flags ...string) bool {
	count := 0
	for _, arg := range args {
		for _, flag := range flags {
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				count++
			}
		}
	}
	return count > 1
}

func b7Field(args []string, name string) string {
	foundValue := ""
	found := false
	for index, arg := range args {
		if (arg == "-f" || arg == "--raw-field" || arg == "-F" || arg == "--field") && index+1 < len(args) {
			value := args[index+1]
			if key, field, hasValue := strings.Cut(value, "="); hasValue && key == name {
				if found {
					return ""
				}
				found, foundValue = true, field
			}
		}
	}
	return foundValue
}

func b7Method(args []string) string {
	if b7RepeatedFlag(args, "-X", "--method") {
		return ""
	}
	method := b7Flag(args, "-X", "--method")
	if method != "" {
		return strings.ToUpper(method)
	}
	if b7Has(args, "-f", "--raw-field", "-F", "--field") {
		return "POST"
	}
	return "GET"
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

func B7CardNotice(prompt string) string {
	if strings.Contains(strings.ToLower(prompt), "gh release create") {
		return "批准后将在 GitHub 上发布正式 release"
	}
	return "执行层检测到合并或打 tag"
}

var (
	b7AuthorizationHeader = regexp.MustCompile(`(?i)(authorization\s*:\s*(?:bearer|token)\s+)[^\s'"]+`)
	b7SecretArgument      = regexp.MustCompile(`(?i)((?:^|[\s=])(?:--)?[a-z0-9_]*(?:token|password|passwd|secret|authorization)[\s=:]+)['"]?[^\s'"]+['"]?`)
	b7URLCredentials      = regexp.MustCompile(`(?i)((?:https?|ssh)://)[^/\s'"]+@`)
)

func B7CommandSnippet(prompt string) string {
	snippet := b7AuthorizationHeader.ReplaceAllString(strings.TrimSpace(prompt), "${1}[redacted]")
	snippet = b7SecretArgument.ReplaceAllString(snippet, "${1}[redacted]")
	snippet = b7URLCredentials.ReplaceAllString(snippet, "${1}[redacted]@")
	if len([]rune(snippet)) > 200 {
		snippet = string([]rune(snippet)[:200])
	}
	return snippet
}
