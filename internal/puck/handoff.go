package puck

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
	"github.com/wu8685/Ariel/internal/relay"
)

type handoffCandidate struct {
	taskID, deviceID, threadID, cwd, title string
	foreign                                bool
}

func (b toolBackend) DeviceHint(ctx context.Context, assistantID, threadID string) (string, []string, error) {
	assistant, err := b.module.store.Assistant(ctx, assistantID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil, nil
		}
		return "", nil, err
	}
	var known []string
	tasks, err := b.module.store.Tasks(ctx, assistantID)
	if err != nil {
		return "", nil, err
	}
	for _, task := range tasks {
		if task.NativeThreadID == threadID {
			known = addDevice(known, task.DeviceID)
		}
	}
	watches, err := b.module.store.ThreadWatches(ctx, assistantID)
	if err != nil {
		return "", nil, err
	}
	for _, watch := range watches {
		if watch.ThreadID == threadID {
			known = addDevice(known, watch.DeviceID)
		}
	}
	return assistant.BrainDeviceID, known, nil
}

func addDevice(known []string, deviceID string) []string {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return known
	}
	for _, existing := range known {
		if existing == deviceID {
			return known
		}
	}
	return append(known, deviceID)
}

func (b toolBackend) HandoffContext(ctx context.Context, query pucktools.HandoffQuery) (pucktools.Handoff, error) {
	assistant, err := b.module.store.Assistant(ctx, query.AssistantID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return pucktools.Handoff{}, nil
		}
		return pucktools.Handoff{}, err
	}
	var blobs []string
	if strings.TrimSpace(query.Instruction) != "" {
		blobs = append(blobs, query.Instruction)
	}
	if query.SourceMessageID != "" {
		pending := b.module.pendingTurn(query.AssistantID)
		if pending.groupID != "" && pending.messageID == query.SourceMessageID {
			message, err := b.module.store.GroupMessage(ctx, pending.groupID, query.SourceMessageID)
			if err != nil {
				return pucktools.Handoff{}, err
			}
			blobs = append(blobs, message.Text)
		} else {
			message, messageErr := b.module.store.Message(ctx, query.AssistantID, query.SourceMessageID)
			if messageErr != nil && !errors.Is(messageErr, sql.ErrNoRows) {
				return pucktools.Handoff{}, messageErr
			}
			if messageErr == nil && message.Role == "user" {
				blobs = append(blobs, message.Text, message.CardJSON)
				if message.ReplyTo != "" {
					reply, replyErr := b.module.store.Message(ctx, query.AssistantID, message.ReplyTo)
					if replyErr != nil && !errors.Is(replyErr, sql.ErrNoRows) {
						return pucktools.Handoff{}, replyErr
					}
					if replyErr == nil {
						blobs = append(blobs, reply.Text, reply.CardJSON)
					}
				}
			}
		}
	}
	for _, id := range query.IncludeMessages {
		message, messageErr := b.module.store.Message(ctx, query.AssistantID, id)
		if messageErr != nil && !errors.Is(messageErr, sql.ErrNoRows) {
			return pucktools.Handoff{}, messageErr
		}
		if messageErr == nil {
			blobs = append(blobs, message.Text, message.CardJSON)
		}
	}
	// A later send_turn, including the call after an INVALID_ARGUMENT retry,
	// often does not repeat the thread id. The task's original user message
	// is what named the referenced session. It is used only to match ids.
	if query.TargetThreadID != "" {
		tasks, taskErr := b.module.store.Tasks(ctx, query.AssistantID)
		if taskErr != nil {
			return pucktools.Handoff{}, taskErr
		}
		for _, task := range tasks {
			if task.NativeThreadID != query.TargetThreadID {
				continue
			}
			if query.TargetDeviceID != "" && task.DeviceID != query.TargetDeviceID {
				continue
			}
			if strings.TrimSpace(task.Goal) != "" {
				blobs = append(blobs, task.Goal)
			}
			if task.Source == "group" || task.SourceMessageID == "" || task.SourceMessageID == query.SourceMessageID {
				continue
			}
			message, messageErr := b.module.store.Message(ctx, query.AssistantID, task.SourceMessageID)
			if messageErr != nil && !errors.Is(messageErr, sql.ErrNoRows) {
				return pucktools.Handoff{}, messageErr
			}
			if messageErr == nil && message.Role == "user" {
				blobs = append(blobs, message.Text)
			}
		}
	}
	candidates, err := b.handoffCandidates(ctx, assistant)
	if err != nil {
		return pucktools.Handoff{}, err
	}
	blob := strings.Join(blobs, "\n")
	if err := b.checkHandoffAccess(ctx, query, blob); err != nil {
		return pucktools.Handoff{}, err
	}
	keys, _ := selectHandoffKeys(candidates, query, blob)
	sessions := make([]pucktools.HandoffSession, 0, len(keys))
	for _, key := range keys {
		candidate := candidates[key]
		facts := b.readSessionFacts(ctx, query.AssistantID, candidate.deviceID, candidate.threadID)
		title := candidate.title
		if candidate.foreign {
			title = ""
		} else if facts.Title != "" {
			title = facts.Title
		}
		sessions = append(sessions, pucktools.HandoffSession{
			Title: title, DeviceID: candidate.deviceID, ThreadID: candidate.threadID,
			CWD: pucktools.ChooseWorkspace(facts.SessionCWD, candidate.cwd, facts.TurnCWD, facts.ThreadCWD, facts.AgentStateDir),
		})
	}
	return pucktools.Handoff{Sessions: sessions}, nil
}

func (b toolBackend) checkHandoffAccess(ctx context.Context, query pucktools.HandoffQuery, blob string) error {
	rows, err := b.module.store.db.QueryContext(ctx, `SELECT assistant_id,task_id,native_thread_id FROM tasks WHERE assistant_id<>?`, query.AssistantID)
	if err != nil {
		return err
	}
	owners := map[string]bool{}
	for rows.Next() {
		var owner, task, thread string
		if err := rows.Scan(&owner, &task, &thread); err != nil {
			rows.Close()
			return err
		}
		matched := mentionAt(blob, task) >= 0 || mentionAt(blob, thread) >= 0
		for _, ref := range query.ReferenceThreads {
			matched = matched || ref == task || ref == thread
		}
		if matched {
			owners[owner] = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for owner := range owners {
		shared, err := b.sameGroup(ctx, query.AssistantID, owner)
		if err != nil {
			return err
		}
		if !shared {
			return pucktools.FinishError{Code: "UNAUTHORIZED"}
		}
	}
	return nil
}

func (b toolBackend) handoffCandidates(ctx context.Context, assistant Assistant) (map[string]handoffCandidate, error) {
	blocked := brainThreadIDs(assistant)
	watches, err := b.module.store.ThreadWatches(ctx, assistant.ID)
	if err != nil {
		return nil, err
	}
	tasks, err := b.module.store.Tasks(ctx, assistant.ID)
	if err != nil {
		return nil, err
	}
	rows, err := b.module.store.db.QueryContext(ctx, `SELECT DISTINCT other.assistant_id FROM group_members own
		JOIN group_members other ON other.group_id=own.group_id
		JOIN groups ON groups.id=own.group_id
		JOIN assistants ON assistants.id=other.assistant_id
		WHERE own.assistant_id=? AND other.assistant_id<>? AND groups.deleted_at IS NULL AND assistants.deleted_at IS NULL`, assistant.ID, assistant.ID)
	if err != nil {
		return nil, err
	}
	var peers []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		peers = append(peers, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for _, peer := range peers {
		peerTasks, err := b.module.store.Tasks(ctx, peer)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, peerTasks...)
	}
	candidates := map[string]handoffCandidate{}
	for _, watch := range watches {
		blockedThread, blockErr := threadBlocked(ctx, b, blocked, watch.ThreadID)
		if blockErr != nil {
			return nil, blockErr
		}
		if watch.ThreadID == "" || watch.DeviceID == "" || blockedThread {
			continue
		}
		key := watch.DeviceID + "\x00" + watch.ThreadID
		candidates[key] = handoffCandidate{deviceID: watch.DeviceID, threadID: watch.ThreadID}
	}
	for _, task := range tasks {
		blockedThread, blockErr := threadBlocked(ctx, b, blocked, task.NativeThreadID)
		if blockErr != nil {
			return nil, blockErr
		}
		if task.NativeThreadID == "" || task.DeviceID == "" || blockedThread {
			continue
		}
		key := task.DeviceID + "\x00" + task.NativeThreadID
		current := candidates[key]
		current.taskID = task.ID
		current.deviceID = task.DeviceID
		current.threadID = task.NativeThreadID
		current.foreign = task.AssistantID != assistant.ID
		if task.CWD != "" {
			current.cwd = task.CWD
		}
		if current.title == "" {
			current.title = task.Goal
		}
		candidates[key] = current
	}
	return candidates, nil
}

func (b toolBackend) sameGroup(ctx context.Context, caller, other string) (bool, error) {
	var count int
	err := b.module.store.db.QueryRowContext(ctx, `SELECT count(*) FROM group_members own JOIN group_members other ON other.group_id=own.group_id
		JOIN groups ON groups.id=own.group_id
		JOIN assistants ON assistants.id=other.assistant_id
		WHERE own.assistant_id=? AND other.assistant_id=? AND groups.deleted_at IS NULL AND assistants.deleted_at IS NULL`, caller, other).Scan(&count)
	return count > 0, err
}

func (b toolBackend) ReadThreadAccess(ctx context.Context, assistantID, deviceID, threadID string) (string, error) {
	if code, err := b.ThreadAccess(ctx, assistantID, deviceID, threadID); code != "" || err != nil {
		return code, err
	}
	tasks, err := b.module.store.TasksForThread(ctx, deviceID, threadID)
	if err != nil {
		return "", err
	}
	for _, task := range tasks {
		if task.AssistantID == assistantID {
			continue
		}
		shared, err := b.sameGroup(ctx, assistantID, task.AssistantID)
		if err != nil {
			return "", err
		}
		if !shared {
			return "UNAUTHORIZED", nil
		}
	}
	return "", nil
}

func threadBlocked(ctx context.Context, b toolBackend, blocked map[string]struct{}, threadID string) (bool, error) {
	if _, found := blocked[threadID]; found {
		return true, nil
	}
	return b.module.store.BrainThreadMatch(ctx, threadID)
}

func brainThreadIDs(assistant Assistant) map[string]struct{} {
	blocked := map[string]struct{}{}
	if assistant.BrainThreadID != "" {
		blocked[assistant.BrainThreadID] = struct{}{}
	}
	var history []string
	_ = json.Unmarshal([]byte(assistant.BrainThreadHistory), &history)
	for _, id := range history {
		if id != "" {
			blocked[id] = struct{}{}
		}
	}
	return blocked
}

func selectHandoffKeys(candidates map[string]handoffCandidate, query pucktools.HandoffQuery, blob string) ([]string, int) {
	excluded := map[string]struct{}{}
	if query.TargetDeviceID != "" && query.TargetThreadID != "" {
		excluded[query.TargetDeviceID+"\x00"+query.TargetThreadID] = struct{}{}
	}
	seen := map[string]struct{}{}
	keys := make([]string, 0, pucktools.MaxHandoffSessions)
	add := func(key string) {
		if key == "" {
			return
		}
		if _, skip := excluded[key]; skip {
			return
		}
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		keys = append(keys, key)
	}
	for _, ref := range query.ReferenceThreads {
		matched := make([]string, 0, 1)
		for key, candidate := range candidates {
			if candidate.taskID == ref || candidate.threadID == ref {
				matched = append(matched, key)
			}
		}
		sort.Strings(matched)
		for _, key := range matched {
			add(key)
		}
	}
	type hit struct {
		key string
		at  int
	}
	var hits []hit
	for key, candidate := range candidates {
		at := mentionAt(blob, candidate.threadID)
		if taskAt := mentionAt(blob, candidate.taskID); taskAt >= 0 && (at < 0 || taskAt < at) {
			at = taskAt
		}
		if at >= 0 {
			hits = append(hits, hit{key: key, at: at})
		}
	}
	for index := 1; index < len(hits); index++ {
		item := hits[index]
		place := index
		for place > 0 && (hits[place-1].at > item.at || (hits[place-1].at == item.at && hits[place-1].key > item.key)) {
			hits[place] = hits[place-1]
			place--
		}
		hits[place] = item
	}
	for _, item := range hits {
		add(item.key)
	}
	omitted := 0
	if len(keys) > pucktools.MaxHandoffSessions {
		omitted = len(keys) - pucktools.MaxHandoffSessions
		keys = keys[:pucktools.MaxHandoffSessions]
	}
	return keys, omitted
}

func mentionAt(blob, id string) int {
	if len(id) < 8 || blob == "" {
		return -1
	}
	return strings.Index(blob, id)
}

func (b toolBackend) readSessionFacts(ctx context.Context, assistantID, deviceID, threadID string) pucktools.SessionFacts {
	result := b.module.bridge.Forward(ctx, relay.Origin{Kind: "puck", AssistantID: assistantID, Trigger: "tool"}, deviceID, "thread.read", mustJSON(map[string]any{"threadId": threadID}))
	if result.Outcome != "accepted" || result.Error != nil || result.Data == nil {
		return pucktools.SessionFacts{}
	}
	return pucktools.ExtractSessionFacts(result.Data)
}
