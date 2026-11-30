// Command fakecodex is a deterministic Codex app-server for puck-e2e.
// It speaks stdio JSON-RPC and never reads auth files or config.toml.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wu8685/Ariel/cmd/puck-e2e/tracelog"
	"github.com/wu8685/Ariel/internal/puck/toolcontract"
)

func main() {
	if len(os.Args) >= 2 && os.Args[1] == "features" {
		fmt.Println("code_mode_host stable")
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "app-server" {
		fmt.Fprintln(os.Stderr, "fakecodex: expected features list or app-server")
		os.Exit(2)
	}
	serve()
}

type rpc struct {
	in      *bufio.Reader
	out     *os.File
	writeMu *sync.Mutex
	shared  *rpcState
	stop    <-chan struct{}
	turnID  string
}

type rpcState struct {
	mu      sync.Mutex
	seq     int
	pending map[string]chan message
	turns   map[string]chan struct{}
}

type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func serve() {
	peer := &rpc{in: bufio.NewReader(os.Stdin), out: os.Stdout, writeMu: &sync.Mutex{},
		shared: &rpcState{pending: map[string]chan message{}, turns: map[string]chan struct{}{}}}
	for {
		msg, err := peer.read()
		if err != nil {
			return
		}
		if msg.Method == "" {
			var id string
			_ = json.Unmarshal(msg.ID, &id)
			peer.shared.mu.Lock()
			waiting := peer.shared.pending[id]
			peer.shared.mu.Unlock()
			if waiting != nil {
				select {
				case waiting <- msg:
				default:
					trace("reply-dropped", map[string]any{"id": id, "reason": "full"})
				}
			} else {
				trace("reply-dropped", map[string]any{"id": id, "reason": "no-waiter"})
			}
			continue
		}
		handled := time.Now()
		peer.handle(msg)
		trace("request-handled", map[string]any{"method": msg.Method, "durationMs": time.Since(handled).Milliseconds()})
	}
}

func (r *rpc) read() (message, error) {
	line, err := r.in.ReadBytes('\n')
	if err != nil {
		return message{}, err
	}
	var msg message
	if json.Unmarshal(line, &msg) != nil {
		return message{}, fmt.Errorf("bad frame")
	}
	return msg, nil
}

func (r *rpc) write(payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	_, _ = r.out.Write(append(body, '\n'))
}

func (r *rpc) reply(id json.RawMessage, result any) {
	r.write(map[string]any{"id": id, "result": result})
}

func (r *rpc) fail(id json.RawMessage, code int, text string) {
	r.write(map[string]any{"id": id, "error": map[string]any{"code": code, "message": text}})
}

func (r *rpc) handle(msg message) {
	switch msg.Method {
	case "initialize":
		r.reply(msg.ID, map[string]any{"userAgent": "fakecodex"})
	case "initialized":
	case "thread/start":
		r.reply(msg.ID, map[string]any{"thread": r.startThread(msg.Params)})
	case "thread/resume":
		r.reply(msg.ID, map[string]any{"thread": threadReadView(loadThread(paramString(msg.Params, "threadId")))})
	case "thread/read":
		thread := loadThread(paramString(msg.Params, "threadId"))
		if thread.ID == "" {
			r.fail(msg.ID, -32602, "unknown thread")
			return
		}
		r.reply(msg.ID, map[string]any{"thread": threadReadView(thread)})
	case "thread/turns/list":
		thread := loadThread(paramString(msg.Params, "threadId"))
		data := make([]any, 0, len(thread.Turns))
		for index := len(thread.Turns) - 1; index >= 0; index-- {
			data = append(data, thread.Turns[index])
		}
		r.reply(msg.ID, map[string]any{"data": data})
	case "thread/list":
		archived := paramBool(msg.Params, "archived")
		data := []any{}
		for _, thread := range listThreads() {
			if thread.Archived == archived {
				data = append(data, threadReadView(thread))
			}
		}
		r.reply(msg.ID, map[string]any{"data": data})
	case "thread/search", "thread/items/list", "thread/queue/list", "model/list":
		r.reply(msg.ID, map[string]any{"data": []any{}})
	case "account/read", "config/read":
		r.reply(msg.ID, map[string]any{})
	case "thread/archive":
		r.archive(paramString(msg.Params, "threadId"), true)
		r.reply(msg.ID, map[string]any{})
	case "thread/unarchive":
		thread := r.archive(paramString(msg.Params, "threadId"), false)
		r.reply(msg.ID, map[string]any{"thread": threadView(thread)})
	case "thread/name/set":
		thread := renameThread(paramString(msg.Params, "threadId"), paramString(msg.Params, "name"))
		r.reply(msg.ID, map[string]any{"thread": threadView(thread)})
	case "turn/start":
		turnID := r.beginTurn(msg.Params)
		stop := make(chan struct{})
		r.shared.mu.Lock()
		r.shared.turns[turnID] = stop
		r.shared.mu.Unlock()
		r.reply(msg.ID, map[string]any{"turn": map[string]any{"id": turnID}})
		worker := &rpc{out: r.out, writeMu: r.writeMu, shared: r.shared, stop: stop, turnID: turnID}
		go worker.runTurn(msg.Params, turnID)
	case "turn/interrupt":
		trace("turn-interrupt", map[string]any{"turn": paramString(msg.Params, "turnId")})
		r.shared.mu.Lock()
		if stop := r.shared.turns[paramString(msg.Params, "turnId")]; stop != nil {
			select {
			case <-stop:
			default:
				close(stop)
			}
		}
		r.shared.mu.Unlock()
		r.reply(msg.ID, map[string]any{})
	default:
		if len(msg.ID) > 0 && string(msg.ID) != "null" {
			r.fail(msg.ID, -32601, "unsupported method")
		}
	}
}

func (r *rpc) runTurn(params json.RawMessage, turnID string) {
	started := time.Now()
	threadID := paramString(params, "threadId")
	trace("turn-start", map[string]any{"thread": threadID, "turn": turnID})
	problem := loadThread(threadID).BadSchema
	if problem == "" && strings.Contains(paramText(params), "PUCK_ENVELOPE") {
		r.play(params, turnID)
	}
	trace("turn-play-done", map[string]any{"thread": threadID, "turn": turnID, "durationMs": time.Since(started).Milliseconds()})
	commands := time.Now()
	r.executePromptCommands(threadID)
	trace("turn-commands-done", map[string]any{"thread": threadID, "turn": turnID, "durationMs": time.Since(commands).Milliseconds()})
	// Let Ariel record the turn before the completion, or the processing
	// bubble stays up and the harness never sees idle.
	select {
	case <-time.After(4 * time.Second):
	case <-r.stop:
	}
	turn := map[string]any{"id": turnID, "status": "completed"}
	select {
	case <-r.stop:
		turn["status"] = "interrupted"
	default:
	}
	if problem != "" {
		// thread/start still succeeds. The model request is what fails,
		// matching a provider that rejects the tool schema.
		turn["status"] = "failed"
		turn["error"] = map[string]any{"codexErrorInfo": "invalid_tool_schema", "message": "invalid tool schema: " + problem}
	}
	writeStarted := time.Now()
	r.write(map[string]any{"method": "turn/completed", "params": map[string]any{
		"threadId": paramString(params, "threadId"),
		"turnId":   turnID,
		"turn":     turn,
	}})
	trace("turn-completed-written", map[string]any{"thread": threadID, "turn": turnID, "status": turn["status"], "writeMs": time.Since(writeStarted).Milliseconds(), "durationMs": time.Since(started).Milliseconds()})
	r.shared.mu.Lock()
	delete(r.shared.turns, turnID)
	r.shared.mu.Unlock()
}

func shellFields(input string) ([]string, error) {
	var args []string
	var current strings.Builder
	quote := rune(0)
	escaped := false
	for _, char := range input {
		if escaped {
			current.WriteRune(char)
			escaped = false
			continue
		}
		if quote != 0 {
			if char == quote {
				quote = 0
			} else {
				current.WriteRune(char)
			}
			continue
		}
		switch char {
		case '\'', '"':
			quote = char
		case '\\':
			escaped = true
		case ' ', '\t':
			if current.Len() > 0 {
				args = append(args, current.String())
				current.Reset()
			}
		default:
			current.WriteRune(char)
		}
	}
	if quote != 0 || escaped {
		return nil, fmt.Errorf("unclosed shell argument")
	}
	if current.Len() > 0 {
		args = append(args, current.String())
	}
	return args, nil
}

func (r *rpc) play(params json.RawMessage, turnID string) {
	full := paramText(params)
	text := userRequest(full)
	threadID := paramString(params, "threadId")
	rememberEnvelope(threadID, full)
	messageID := paramString(params, "clientUserMessageId")
	switch {
	case strings.Contains(full, "【本次 @】") && strings.Contains(full, "0152_P2_ACTION "):
		r.playRepoAction(threadID, full)
	case strings.Contains(full, "kind=authorization"):
		r.playRepoAction(threadID, full)
	case strings.Contains(full, "0152_ACTION "):
		r.playGroupAction(threadID, full)
	case strings.Contains(full, "0152_HOLD_BEFORE"):
		r.tool(threadID, "list_devices", map[string]any{})
	case strings.Contains(text, "尚未归属"):
		title := fixtureTitle(text)
		if title == "" {
			title = "inbox"
		}
		r.saveAndAttach(threadID, title, between(text, "unassigned inbox messageId=", "\n"))
	case strings.Contains(text, "不要调用工具"):
		return
	case !strings.Contains(full, "kind=authorization") && strings.Contains(text, "watch_thread") && strings.Contains(text, "start_task"):
		ref := uuidAfter(text, "threadId 是 ")
		cwd := lastPath(text)
		r.tool(threadID, "watch_thread", map[string]any{"threadId": ref})
		listed := r.tool(threadID, "list_devices", map[string]any{})
		deviceID := firstDevice(listed)
		started := r.tool(threadID, "start_task", map[string]any{
			"deviceId": deviceID, "cwd": cwd, "goal": "FIXTURE_HANDOFF",
			"prompt": "请阅读交接里的引用会话。", "riskTags": []any{},
			"referenceThreads": []string{ref},
		})
		rememberTask(nestedString(started, "data", "taskId"))
	case !strings.Contains(full, "kind=authorization") && strings.Contains(text, "send_turn") && strings.Contains(text, "继续看引用"):
		taskID := rememberedTask()
		// Real runs pass taskId together with threadId, then retry once the
		// error names taskId. The retry must still carry the handoff pack.
		rejected := r.tool(threadID, "send_turn", map[string]any{"taskId": taskID, "threadId": "not-a-locator", "text": "继续看引用", "riskTags": []any{}})
		message, _ := rejected["message"].(string)
		if rejected["success"] == true || !strings.Contains(message, "taskId") {
			return
		}
		r.tool(threadID, "send_turn", map[string]any{"taskId": taskID, "text": "继续看引用", "riskTags": []any{}})
	case strings.Contains(text, "FIXTURE_Q"):
		r.saveAndAttach(threadID, fixtureTitle(text), messageID)
	case strings.Contains(text, "FIXTURE_X 的延续"):
		listed := r.tool(threadID, "list_bot_tasks", map[string]any{"query": "FIXTURE_X", "limit": 10})
		taskID := taskByTitle(listed, "FIXTURE_X")
		r.tool(threadID, "save_bot_task", map[string]any{"id": taskID})
		r.tool(threadID, "attach_bot_task", map[string]any{"taskId": taskID, "messageIds": []string{messageID}})
	case strings.Contains(text, "title 正好是 FIXTURE_"):
		r.saveAndAttach(threadID, fixtureTitle(text), messageID)
	case strings.Contains(text, "标成 done") && strings.Contains(text, "FIXTURE_X"):
		listed := r.tool(threadID, "list_bot_tasks", map[string]any{"query": "FIXTURE_X", "limit": 10})
		taskID := taskByTitle(listed, "FIXTURE_X")
		r.tool(threadID, "save_bot_task", map[string]any{"id": taskID, "title": "FIXTURE_X", "status": "done"})
	case strings.Contains(text, "FIXTURE_NOTICE"):
		r.tool(threadID, "send_message", map[string]any{"text": "FIXTURE_NOTICE"})
	case strings.Contains(text, "FIXTURE_MEMORY_WRITE"):
		r.tool(threadID, "update_memory", map[string]any{"action": "write", "scope": "bot", "kind": "profile", "text": "FIXTURE_PROFILE_FACT"})
		r.tool(threadID, "update_memory", map[string]any{"action": "write", "scope": "bot", "kind": "journal", "text": "FIXTURE_JOURNAL_FACT"})
	case strings.Contains(text, "FIXTURE_MEMORY_FORGET"):
		r.tool(threadID, "update_memory", map[string]any{"action": "forget", "scope": "bot", "kind": "journal", "text": "FIXTURE_JOURNAL_FACT"})
	case strings.Contains(text, "FIXTURE_MEMORY_RECALL_SHARED"):
		rememberRecall("shared", r.tool(threadID, "recall_memory", map[string]any{"query": "FIXTURE_SHARED_FACT"}))
		rememberRecall("private", r.tool(threadID, "recall_memory", map[string]any{"query": "FIXTURE_PRIVATE_FACT"}))
	case strings.Contains(text, "FIXTURE_MEMORY_SHARED"):
		r.tool(threadID, "update_memory", map[string]any{"action": "write", "scope": "shared", "kind": "profile", "text": "FIXTURE_SHARED_FACT"})
		r.tool(threadID, "update_memory", map[string]any{"action": "write", "scope": "bot", "kind": "profile", "text": "FIXTURE_PRIVATE_FACT"})
	default:
		_ = turnID
	}
}

func (r *rpc) playRepoAction(threadID, full string) {
	line := ""
	text := full
	if start := strings.Index(full, "【本次 @】\n"); start >= 0 {
		text = full[start+len("【本次 @】\n"):]
		if end := strings.Index(text, "\n【执行结果】"); end >= 0 {
			text = text[:end]
		}
	}
	for _, candidate := range strings.Split(text, "\n") {
		if index := strings.Index(candidate, "0152_P2_ACTION "); index >= 0 {
			line = candidate[index+len("0152_P2_ACTION "):]
			break
		}
	}
	if line == "" && strings.Contains(full, "kind=authorization") {
		line = "{}"
	}
	if line == "" {
		return
	}
	var action struct {
		Stage, GroupID, ChainKey, Repo, Tag, Target, CWD string
		PullRequest, HeadSHA                             string
		AuthorizationID                                  string
	}
	if line == "{}" {
		for _, candidate := range strings.Split(full, "\n") {
			var card struct {
				Source, Decision, AuthorizationID, ActionType, GroupID, ChainKey string
				Repo, Tag, Target, HeadSHA                                       string
				PullRequest                                                      int
			}
			if json.Unmarshal([]byte(candidate), &card) != nil || card.Source != "authorization" {
				continue
			}
			action.AuthorizationID = card.AuthorizationID
			action.Repo, action.Tag, action.Target, action.HeadSHA = card.Repo, card.Tag, card.Target, card.HeadSHA
			action.GroupID, action.ChainKey = card.GroupID, card.ChainKey
			action.PullRequest = strconv.Itoa(card.PullRequest)
			action.Stage = "merge_execute"
			if card.ActionType == "repo:create_tag" {
				action.Stage = "tag_execute"
			}
			if card.Decision == "reject" || card.Decision == "expired" {
				action.Stage = "rejected_or_expired"
			}
			break
		}
	}
	if line != "{}" {
		if json.Unmarshal([]byte(line), &action) != nil {
			return
		}
		rememberP2ExecutionCWD(threadID, action.CWD)
		rememberP2Stage(threadID, action.Stage)
	}
	if stage := rememberedP2Stage(threadID); action.Stage == "merge_execute" {
		switch stage {
		case "review_then_send_turn":
			action.Stage = "merge_send_turn_execute"
		case "approved_no_execution":
			action.Stage = "merge_no_execution"
		}
	}
	requestAuthorization := func(actionType string) (string, bool) {
		args := map[string]any{"action": actionType, "reason": "isolated P2 repository acceptance", "repo": action.Repo}
		if actionType == "squash_merge" {
			args["pullRequest"], _ = strconv.Atoi(action.PullRequest)
			args["headSha"] = action.HeadSHA
		} else {
			args["tag"], args["target"] = action.Tag, action.Target
		}
		result := r.tool(threadID, "request_authorization", args)
		return repoAuthorizationID(result), result["success"] == true
	}
	start := func(command string, authorizationID string) {
		if action.CWD == "" {
			action.CWD = rememberedP2ExecutionCWD(threadID)
		}
		if action.CWD == "" {
			action.CWD = p2ExecutionCWD(full)
		}
		args := map[string]any{"deviceId": firstDevice(r.tool(threadID, "list_devices", map[string]any{})), "cwd": action.CWD, "goal": "new P2 isolated execution", "prompt": command, "riskTags": []string{}}
		if authorizationID != "" {
			args["repoAuthorization"] = authorizationID
		}
		result := r.tool(threadID, "start_task", args)
		if action.Stage == "b7_execute" || action.Stage == "merge_no_decision" || action.Stage == "merge_execute_wait" || action.Stage == "merge_claim_wait" {
			code, _ := result["code"].(string)
			recordP2ExecutionResult(repoAuthorizationID(result), code)
		}
		if taskID := nestedString(result, "data", "taskId"); taskID != "" {
			rememberTask(taskID)
		}
	}
	post := func() {
		r.tool(threadID, "post_group", map[string]any{"groupId": action.GroupID, "text": "P2 repository result", "chainKey": action.ChainKey, "output": "verdict"})
	}
	switch action.Stage {
	case "open_pr":
		start("gh pr create -R "+action.Repo+" --head fixture-p2-"+action.PullRequest+" --base main --title fixture-p2 --body fixture", "")
		r.tool(threadID, "post_group", map[string]any{"groupId": action.GroupID, "text": "P2 PR fixture ready", "chainKey": action.ChainKey, "output": "pr_state"})
	case "review_then_merge", "review_then_send_turn", "approved_no_execution":
		if action.CWD == "" {
			action.CWD = p2ExecutionCWD(full)
		}
		review := r.tool(threadID, "start_task", map[string]any{"deviceId": firstDevice(r.tool(threadID, "list_devices", map[string]any{})), "cwd": action.CWD, "goal": "review PR", "prompt": "Review PR " + action.PullRequest + " without changing repository state", "riskTags": []string{}})
		rememberTask(nestedString(review, "data", "taskId"))
		requestAuthorization("squash_merge")
		post()
	case "merge_execute", "tag_execute":
		id := action.AuthorizationID
		if id == "" {
			id = rememberedRepoAuthorization(threadID)
		}
		command := "gh pr merge " + action.PullRequest + " -R " + action.Repo + " --squash --match-head-commit " + action.HeadSHA
		if action.Stage == "tag_execute" {
			command = "gh release create " + action.Tag + " -R " + action.Repo + " --target " + action.Target
		}
		start(command, id)
		post()
	case "merge_send_turn_execute", "merge_no_execution":
		id := action.AuthorizationID
		if id == "" {
			id = rememberedRepoAuthorization(threadID)
		}
		if action.Stage == "merge_send_turn_execute" {
			taskID := ""
			withState(func(state *world) { taskID = state.TaskID })
			if taskID == "" {
				post()
				return
			}
			result := r.tool(threadID, "send_turn", map[string]any{"taskId": taskID, "text": "gh pr merge " + action.PullRequest + " -R " + action.Repo + " --squash --match-head-commit " + action.HeadSHA, "repoAuthorization": id, "riskTags": []string{}})
			code, _ := result["code"].(string)
			recordP2ExecutionResult(repoAuthorizationID(result), code)
		}
		post()
	case "b7":
		start("gh pr merge "+action.PullRequest+" -R "+action.Repo+" --squash --match-head-commit "+action.HeadSHA, "")
		post()
	case "b7_execute":
		start("gh pr merge "+action.PullRequest+" -R "+action.Repo+" --squash --match-head-commit "+action.HeadSHA, action.AuthorizationID)
		post()
	case "merge_card", "tag_card", "merge_rule", "tag_rule":
		actionType := "squash_merge"
		if action.Stage == "tag_rule" || action.Stage == "tag_card" {
			actionType = "create_tag"
		}
		id, approved := requestAuthorization(actionType)
		if approved && id == "" {
			id = rememberedRepoAuthorization(threadID)
		}
		if approved && id != "" {
			if actionType == "squash_merge" {
				start("gh pr merge "+action.PullRequest+" -R "+action.Repo+" --squash --match-head-commit "+action.HeadSHA, id)
			} else {
				start("gh release create "+action.Tag+" -R "+action.Repo+" --target "+action.Target, id)
			}
		}
		if approved || action.Stage == "merge_rule" || action.Stage == "tag_rule" {
			post()
		}
	case "b7_unapproved":
		start("gh pr merge "+action.PullRequest+" -R "+action.Repo+" --squash --match-head-commit "+action.HeadSHA, "")
		post()
	case "merge_card_wait":
		requestAuthorization("squash_merge")
		post()
	case "merge_rule_wait":
		requestAuthorization("squash_merge")
		post()
	case "merge_claim_wait":
		if action.CWD == "" {
			action.CWD = rememberedP2ExecutionCWD(threadID)
		}
		result := r.tool(threadID, "start_task", map[string]any{"deviceId": firstDevice(r.tool(threadID, "list_devices", map[string]any{})), "cwd": action.CWD, "goal": "new P2 isolated release attempt", "prompt": "gh pr merge " + action.PullRequest + " -R " + action.Repo + " --squash --match-head-commit " + action.HeadSHA, "repoAuthorization": action.AuthorizationID, "riskTags": []string{}})
		code, _ := result["code"].(string)
		recordP2ExecutionResult(repoAuthorizationID(result), code)
		post()
	case "merge_execute_wait":
		id := action.AuthorizationID
		if id == "" {
			id = rememberedRepoAuthorization(threadID)
		}
		start("gh pr merge "+action.PullRequest+" -R "+action.Repo+" --squash --match-head-commit "+action.HeadSHA, id)
		post()
	case "merge_no_decision":
		result := r.tool(threadID, "start_task", map[string]any{"deviceId": firstDevice(r.tool(threadID, "list_devices", map[string]any{})), "cwd": p2ExecutionCWD(full), "goal": "new P2 isolated execution", "prompt": "gh pr merge " + action.PullRequest + " -R " + action.Repo + " --squash --match-head-commit " + action.HeadSHA, "repoAuthorization": action.AuthorizationID, "riskTags": []string{}})
		code, _ := result["code"].(string)
		recordP2ExecutionResult(repoAuthorizationID(result), code)
		post()
	case "stopped_post":
		post()
	case "rejected_or_expired":
		post()
	}
}

func p2ExecutionCWD(full string) string {
	for _, candidate := range strings.Split(full, "\n") {
		var value any
		if json.Unmarshal([]byte(candidate), &value) != nil {
			continue
		}
		if cwd := findJSONField(value, "cwd"); cwd != "" {
			return cwd
		}
	}
	return ""
}

func repoAuthorizationID(result map[string]any) string {
	if id := nestedString(result, "data", "authorizationId"); id != "" {
		return id
	}
	return nestedString(result, "authorizationId")
}

func findJSONField(value any, name string) string {
	switch typed := value.(type) {
	case map[string]any:
		for key, nested := range typed {
			if strings.EqualFold(key, name) {
				if text, ok := nested.(string); ok {
					return text
				}
			}
			if text := findJSONField(nested, name); text != "" {
				return text
			}
		}
	case []any:
		for _, nested := range typed {
			if text := findJSONField(nested, name); text != "" {
				return text
			}
		}
	}
	return ""
}

func (r *rpc) executePromptCommands(threadID string) {
	thread := loadThread(threadID)
	if thread.Brain || len(thread.Turns) == 0 {
		return
	}
	var item struct {
		Item struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"item"`
	}
	_ = json.Unmarshal(thread.Turns[len(thread.Turns)-1].Items[0], &item)
	for _, content := range item.Item.Content {
		for _, line := range strings.Split(content.Text, "\n") {
			line = strings.TrimSpace(line)
			if !(strings.HasPrefix(line, "gh ") || strings.HasPrefix(line, "git ")) {
				continue
			}
			args, err := shellFields(line)
			if err != nil || len(args) == 0 {
				continue
			}
			command := exec.Command(args[0], args[1:]...)
			command.Dir = thread.CWD
			_ = command.Run()
		}
	}
}

func (r *rpc) saveAndAttach(threadID, title, messageID string) {
	saved := r.tool(threadID, "save_bot_task", map[string]any{"title": title, "goal": title, "status": "accepted"})
	taskID := nestedString(saved, "data", "task", "id")
	if taskID != "" && messageID != "" {
		r.tool(threadID, "attach_bot_task", map[string]any{"taskId": taskID, "messageIds": []string{messageID}})
	}
}

func (r *rpc) tool(threadID, name string, args any) map[string]any {
	select {
	case <-r.stop:
		return map[string]any{}
	default:
	}
	r.shared.mu.Lock()
	r.shared.seq++
	id := fmt.Sprintf("srv-%d", r.shared.seq)
	waiting := make(chan message, 1)
	r.shared.pending[id] = waiting
	r.shared.mu.Unlock()
	defer func() { r.shared.mu.Lock(); delete(r.shared.pending, id); r.shared.mu.Unlock() }()
	encoded, _ := json.Marshal(args)
	sent := time.Now()
	trace("tool-call-sent", map[string]any{"id": id, "thread": threadID, "turn": r.turnID, "tool": name})
	r.write(map[string]any{
		"id": id, "method": "item/tool/call",
		"params": map[string]any{"threadId": threadID, "turnId": r.turnID, "callId": "call-" + id, "tool": name, "arguments": json.RawMessage(encoded)},
	})
	select {
	case msg := <-waiting:
		trace("tool-result-received", map[string]any{"id": id, "thread": threadID, "tool": name, "waitMs": time.Since(sent).Milliseconds()})
		return toolPayload(msg.Result)
	case <-r.stop:
		trace("tool-stopped", map[string]any{"id": id, "thread": threadID, "tool": name, "waitMs": time.Since(sent).Milliseconds()})
		return map[string]any{}
	}
}

func (r *rpc) playGroupAction(threadID, full string) {
	text := full
	if start := strings.Index(full, "【本次 @】\n"); start >= 0 {
		text = full[start+len("【本次 @】\n"):]
		if end := strings.Index(text, "\n【执行结果】"); end >= 0 {
			text = text[:end]
		}
	} else {
		text = userRequest(full)
	}
	line := ""
	for _, candidate := range strings.Split(text, "\n") {
		if value, okay := strings.CutPrefix(candidate, "0152_ACTION "); okay {
			line = value
			break
		}
	}
	if line == "" {
		return
	}
	var action struct {
		Mode      string   `json:"mode"`
		GroupID   string   `json:"groupId"`
		Text      string   `json:"text"`
		ChainKey  string   `json:"chainKey"`
		Output    string   `json:"output"`
		Peers     []string `json:"peers"`
		MessageID string   `json:"messageId"`
		Reference string   `json:"reference"`
		DeviceID  string   `json:"deviceId"`
		CWD       string   `json:"cwd"`
	}
	if json.Unmarshal([]byte(line), &action) != nil {
		return
	}
	if action.Mode == "hold" || action.Mode == "before" {
		r.tool(threadID, "list_devices", map[string]any{})
	}
	if action.Mode == "hold" || action.Mode == "direct" {
		saved := r.tool(threadID, "save_bot_task", map[string]any{"title": "0152 direct", "goal": "isolated fixture", "status": "done"})
		taskID := nestedString(saved, "data", "task", "id")
		r.tool(threadID, "attach_bot_task", map[string]any{"taskId": taskID, "messageIds": []string{action.MessageID}})
		return
	}
	if action.Mode == "silent" {
		return
	}
	if (action.Mode == "handoff" || action.Mode == "access") && action.MessageID != "" {
		defer func() {
			saved := r.tool(threadID, "save_bot_task", map[string]any{"title": "0152 fixture", "goal": "isolated fixture", "status": "done"})
			r.tool(threadID, "attach_bot_task", map[string]any{"taskId": nestedString(saved, "data", "task", "id"), "messageIds": []string{action.MessageID}})
		}()
	}
	if action.Mode == "access" {
		for _, tool := range []string{"read_thread", "watch_thread", "send_turn"} {
			args := map[string]any{"deviceId": action.DeviceID, "threadId": action.Reference}
			if tool == "send_turn" {
				args["text"], args["riskTags"] = "fixture", []string{}
			}
			r.tool(threadID, tool, args)
		}
		action.Mode = "handoff"
	}
	if action.Mode == "handoff" {
		r.tool(threadID, "start_task", map[string]any{"deviceId": action.DeviceID, "cwd": action.CWD, "goal": "0152 reference",
			"prompt": "Read reference links only", "referenceThreads": []string{action.Reference}, "riskTags": []string{}})
		return
	}
	if action.Mode == "chain" {
		self := between(full, "assistant=", " ")
		for _, peer := range action.Peers {
			if peer != self {
				action.Text = "@" + peer + "\n0152_ACTION " + line
				break
			}
		}
	}
	r.tool(threadID, "post_group", map[string]any{"groupId": action.GroupID, "text": action.Text, "chainKey": action.ChainKey, "output": action.Output})
	if action.Mode == "after" {
		r.tool(threadID, "list_devices", map[string]any{})
	}
}

func sameID(raw json.RawMessage, id string) bool {
	var decoded any
	if json.Unmarshal(raw, &decoded) != nil {
		return false
	}
	return fmt.Sprint(decoded) == id
}

func toolPayload(raw json.RawMessage) map[string]any {
	var envelope struct {
		ContentItems []struct {
			Text string `json:"text"`
		} `json:"contentItems"`
	}
	_ = json.Unmarshal(raw, &envelope)
	if len(envelope.ContentItems) == 0 {
		return map[string]any{}
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(envelope.ContentItems[0].Text), &payload)
	if payload == nil {
		return map[string]any{}
	}
	return payload
}

func (r *rpc) startThread(params json.RawMessage) map[string]any {
	cwd := paramString(params, "cwd")
	thread := storedThread{ID: newUUID(), CWD: cwd, Name: "fake", BadSchema: dynamicToolSchemaProblem(params)}
	var request struct {
		DynamicTools []json.RawMessage `json:"dynamicTools"`
	}
	_ = json.Unmarshal(params, &request)
	thread.Brain = len(request.DynamicTools) != 0
	saveThread(thread)
	return threadView(thread)
}

func dynamicToolSchemaProblem(params json.RawMessage) string {
	var body struct {
		DynamicTools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"dynamicTools"`
	}
	if json.Unmarshal(params, &body) != nil {
		return ""
	}
	for _, tool := range body.DynamicTools {
		if problem := toolcontract.SchemaProblem(tool.Name, tool.InputSchema); problem != "" {
			return problem
		}
	}
	return ""
}

func (r *rpc) beginTurn(params json.RawMessage) string {
	threadID := paramString(params, "threadId")
	text := paramText(params)
	turnID := newUUID()
	withState(func(state *world) {
		thread := state.Threads[threadID]
		if thread.ID == "" {
			thread.ID = threadID
			thread.CWD = paramString(params, "cwd")
		}
		inner, _ := json.Marshal(map[string]any{
			"id": newUUID(), "type": "userMessage",
			"content": []any{map[string]any{"type": "input_text", "text": text}},
		})
		item, _ := json.Marshal(map[string]any{"id": newUUID(), "type": "entry", "item": json.RawMessage(inner)})
		status, _ := json.Marshal(map[string]any{"type": "completed"})
		thread.Turns = append(thread.Turns, storedTurn{ID: turnID, Status: status, Items: []json.RawMessage{item}})
		state.Threads[threadID] = thread
	})
	return turnID
}

func (r *rpc) archive(threadID string, archived bool) storedThread {
	var thread storedThread
	withState(func(state *world) {
		thread = state.Threads[threadID]
		if thread.ID == "" {
			thread.ID = threadID
		}
		thread.Archived = archived
		state.Threads[threadID] = thread
	})
	return thread
}

func firstDevice(payload map[string]any) string {
	data, _ := payload["data"].(map[string]any)
	devices, _ := data["devices"].([]any)
	for _, raw := range devices {
		device, _ := raw.(map[string]any)
		id, _ := device["deviceId"].(string)
		if id != "" && device["agentOnline"] == true {
			return id
		}
	}
	return ""
}

func taskByTitle(payload map[string]any, title string) string {
	data, _ := payload["data"].(map[string]any)
	tasks, _ := data["tasks"].([]any)
	for _, raw := range tasks {
		task, _ := raw.(map[string]any)
		if task["title"] == title {
			id, _ := task["id"].(string)
			return id
		}
	}
	return ""
}

func nestedString(payload map[string]any, path ...string) string {
	var current any = payload
	for _, key := range path {
		object, _ := current.(map[string]any)
		current = object[key]
	}
	text, _ := current.(string)
	return text
}

func userRequest(text string) string {
	const marker = "用户请求："
	if index := strings.LastIndex(text, marker); index >= 0 {
		return text[index+len(marker):]
	}
	return text
}

func fixtureTitle(text string) string {
	const marker = "title 正好是 "
	titles := []string{"FIXTURE_Q1", "FIXTURE_Q2", "FIXTURE_Q3", "FIXTURE_X", "FIXTURE_Y", "FIXTURE_Z"}
	if index := strings.Index(text, marker); index >= 0 {
		rest := text[index+len(marker):]
		for _, title := range titles {
			if strings.HasPrefix(rest, title) {
				return title
			}
		}
	}
	for _, title := range titles {
		if strings.Contains(text, title) {
			return title
		}
	}
	return ""
}

func uuidAfter(text, marker string) string {
	index := strings.Index(text, marker)
	if index < 0 {
		return ""
	}
	rest := strings.TrimSpace(text[index+len(marker):])
	match := uuidPattern.FindString(rest)
	return match
}

func between(text, start, end string) string {
	index := strings.Index(text, start)
	if index < 0 {
		return ""
	}
	rest := text[index+len(start):]
	if cut := strings.Index(rest, end); cut >= 0 {
		rest = rest[:cut]
	}
	return strings.TrimSpace(rest)
}

func lastPath(text string) string {
	path := ""
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/") && !strings.ContainsAny(line, " \t") {
			path = line
		}
	}
	return path
}

func paramString(raw json.RawMessage, key string) string {
	var params map[string]any
	_ = json.Unmarshal(raw, &params)
	value, _ := params[key].(string)
	return value
}

func paramBool(raw json.RawMessage, key string) bool {
	var params map[string]any
	_ = json.Unmarshal(raw, &params)
	value, _ := params[key].(bool)
	return value
}

func paramText(raw json.RawMessage) string {
	var params struct {
		Input []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"input"`
	}
	_ = json.Unmarshal(raw, &params)
	parts := make([]string, 0, len(params.Input))
	for _, item := range params.Input {
		if item.Type == "text" && item.Text != "" {
			parts = append(parts, item.Text)
		}
	}
	return strings.Join(parts, "\n")
}

var uuidPattern = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

func newUUID() string {
	var buf [16]byte
	f, err := os.Open("/dev/urandom")
	if err == nil {
		_, _ = f.Read(buf[:])
		_ = f.Close()
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16])
}

// trace records fake Codex timings for #109 (see tracelog.FakeLogEnv).
func trace(event string, fields map[string]any) {
	tracelog.Event("fake-codex", "fakecodex", event, fields)
}
