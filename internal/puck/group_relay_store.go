package puck

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

type relayChain struct {
	ID, GroupID, Key, Status, LastMessageID, LastAssistantID, LastOutput string
	Hops, Idle, Cap                                                      int
}

type groupPost struct {
	Message    GroupMessage
	WakeID     string
	ReceiptKey string
	Chain      string
	Output     string
	CountHop   bool
}

func (s *Store) commitGroupPost(ctx context.Context, post groupPost, now time.Time) (map[string]any, []string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	if post.ReceiptKey == "" {
		post.ReceiptKey = post.WakeID
	}
	if post.WakeID != "" {
		var cached, author string
		err := tx.QueryRowContext(ctx, `SELECT assistant_id,result_json FROM group_posts WHERE wake_id=?`, post.ReceiptKey).Scan(&author, &cached)
		if err == nil {
			if author != post.Message.AuthorAssistantID {
				return nil, nil, errors.New("wake belongs to another assistant")
			}
			var result map[string]any
			if err := json.Unmarshal([]byte(cached), &result); err != nil {
				return nil, nil, err
			}
			if result["groupId"] != post.Message.GroupID {
				return nil, nil, pucktools.FinishError{Code: "WAKE_GROUP_MISMATCH"}
			}
			return result, nil, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
	}
	var existingGroup, existingText, existingAuthor, existingRole string
	err = tx.QueryRowContext(ctx, `SELECT group_id,text,author_assistant_id,role FROM group_messages WHERE id=?`, post.Message.ID).Scan(&existingGroup, &existingText, &existingAuthor, &existingRole)
	if err == nil {
		if existingGroup != post.Message.GroupID || existingText != post.Message.Text || existingAuthor != post.Message.AuthorAssistantID || existingRole != post.Message.Role {
			return nil, nil, errors.New("message id is already used")
		}
		return map[string]any{"messageId": post.Message.ID, "posted": true}, nil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	var group Group
	err = tx.QueryRowContext(ctx, `SELECT id,owner_assistant_id,unmentioned_policy,relay_enabled,hop_cap FROM groups WHERE id=? AND deleted_at IS NULL`, post.Message.GroupID).Scan(&group.ID, &group.OwnerAssistantID, &group.UnmentionedPolicy, &group.RelayEnabled, &group.HopCap)
	if err != nil {
		return nil, nil, err
	}
	members, err := tx.QueryContext(ctx, `SELECT a.id,a.name FROM group_members m JOIN assistants a ON a.id=m.assistant_id WHERE m.group_id=? AND a.deleted_at IS NULL ORDER BY m.position`, group.ID)
	if err != nil {
		return nil, nil, err
	}
	for members.Next() {
		var member GroupMember
		if err := members.Scan(&member.AssistantID, &member.Name); err != nil {
			members.Close()
			return nil, nil, err
		}
		group.Members = append(group.Members, member)
	}
	err = members.Err()
	members.Close()
	if err != nil {
		return nil, nil, err
	}
	targets := groupMentions(group.Members, post.Message.AuthorAssistantID, post.Message.Text)
	isUser := post.Message.Role == "user"
	var chain relayChain
	var ambiguous bool
	if isUser {
		chain, ambiguous, err = resumeGroupChain(ctx, tx, group.ID, post.Message.Text, len(targets) == 0, now)
		if err != nil {
			return nil, nil, err
		}
		if chain.ID != "" {
			post.Chain = chain.Key
			if len(targets) == 0 && groupHasMember(group, chain.LastAssistantID) {
				targets = []string{chain.LastAssistantID}
			}
		}
		if len(targets) == 0 && !ambiguous && group.UnmentionedPolicy == "owner" && groupHasMember(group, group.OwnerAssistantID) {
			targets = []string{group.OwnerAssistantID}
		}
	}
	if post.Chain == "" && len(targets) > 0 {
		post.Chain = "group:" + post.Message.ID
	}
	if !isUser && len(targets) > 0 {
		post.CountHop = true
	}
	if post.Chain != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO group_relay_chains(id,group_id,chain_key,hop_cap,status,created_at,updated_at)
			VALUES(?,?,?,?,'active',?,?) ON CONFLICT(group_id,chain_key) DO NOTHING`,
			newUUID(), group.ID, post.Chain, group.HopCap, nowText(now), nowText(now)); err != nil {
			return nil, nil, err
		}
		err := tx.QueryRowContext(ctx, `SELECT id,chain_key,hop_count,idle_hops,hop_cap,status,last_assistant_id FROM group_relay_chains WHERE group_id=? AND chain_key=?`,
			group.ID, post.Chain).Scan(&chain.ID, &chain.Key, &chain.Hops, &chain.Idle, &chain.Cap, &chain.Status, &chain.LastAssistantID)
		if err != nil {
			return nil, nil, err
		}
	}
	justStopped := false
	if post.CountHop && chain.ID != "" && chain.Status == "active" {
		chain.Hops++
		if post.Output == "none" {
			chain.Idle++
		} else {
			chain.Idle = 0
		}
		if chain.Hops >= chain.Cap || chain.Idle >= 2 {
			chain.Status = "stopped"
			justStopped = true
		}
		if _, err := tx.ExecContext(ctx, `UPDATE group_relay_chains SET hop_count=?,idle_hops=?,status=?,last_message_id=?,last_assistant_id=?,last_output=?,updated_at=? WHERE id=?`,
			chain.Hops, chain.Idle, chain.Status, post.Message.ID, post.Message.AuthorAssistantID, post.Output, nowText(now), chain.ID); err != nil {
			return nil, nil, err
		}
	}
	if justStopped {
		if _, err := tx.ExecContext(ctx, `DELETE FROM brain_wakes WHERE
			task_key IN (SELECT 'group:'||message_id FROM group_message_context WHERE group_id=? AND chain_key=?)`,
			group.ID, post.Chain); err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM bot_inbox WHERE source='group' AND
			message_id IN (SELECT message_id FROM group_message_context WHERE group_id=? AND chain_key=?)`,
			group.ID, post.Chain); err != nil {
			return nil, nil, err
		}
	}
	var enabled string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM puck_settings WHERE key='group_relay_enabled'`).Scan(&enabled); err != nil {
		return nil, nil, err
	}
	if !group.RelayEnabled || enabled != "1" || chain.Status == "stopped" || ambiguous {
		targets = nil
	}
	if targets == nil {
		targets = []string{}
	}
	if err := insertGroupPost(ctx, tx, post.Message, now); err != nil {
		return nil, nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO group_message_context(message_id,group_id,chain_key) VALUES(?,?,?)`, post.Message.ID, group.ID, post.Chain); err != nil {
		return nil, nil, err
	}
	if justStopped || ambiguous {
		kind, text := "relay_stopped", "@Walk 接力已暂停，请回复后继续。chainKey="+post.Chain
		if ambiguous {
			kind, text = "relay_clarify", "@Walk 有多条暂停的接力，请点名要继续的 chainKey 或 issue / PR。"
		}
		if err := insertGroupPost(ctx, tx, GroupMessage{ID: "relay-notice:" + post.Message.ID, GroupID: group.ID, Role: "system", Kind: kind, Text: text}, now); err != nil {
			return nil, nil, err
		}
	}
	for _, assistantID := range targets {
		if _, err := tx.ExecContext(ctx, `INSERT INTO bot_inbox(assistant_id,source,message_id,group_id,created_at) VALUES(?,'group',?,?,?) ON CONFLICT DO NOTHING`,
			assistantID, post.Message.ID, group.ID, nowText(now)); err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO brain_wakes(id,assistant_id,task_key,dedupe_key,status,summary,not_before,created_at)
			VALUES(?,?,?,?,'group_mention','',?,?) ON CONFLICT(assistant_id,task_key) DO NOTHING`,
			newUUID(), assistantID, "group:"+post.Message.ID, "group:"+post.Message.ID+":"+assistantID, nowText(now), nowText(now)); err != nil {
			return nil, nil, err
		}
	}
	result := map[string]any{
		"messageId": post.Message.ID, "groupId": group.ID, "posted": true,
		"mentions": targets, "chainKey": post.Chain, "hop": chain.Hops, "wakeId": post.WakeID,
	}
	if post.WakeID != "" {
		body, err := json.Marshal(result)
		if err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO group_posts(wake_id,assistant_id,result_json) VALUES(?,?,?)`, post.ReceiptKey, post.Message.AuthorAssistantID, string(body)); err != nil {
			return nil, nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, err
	}
	s.markChanged()
	return result, targets, nil
}

func insertGroupPost(ctx context.Context, tx *sql.Tx, message GroupMessage, now time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO group_messages(id,group_id,role,author_assistant_id,kind,text,created_at) VALUES(?,?,?,?,?,?,?)`,
		message.ID, message.GroupID, message.Role, message.AuthorAssistantID, message.Kind, message.Text, nowText(now))
	return err
}

var issueReference = regexp.MustCompile(`(?:#[0-9]+\b|/(?:issues|pull)/[0-9]+\b)`)

func chainNamed(text, key string) bool {
	if exactChainNamed(text, key) {
		return true
	}
	for _, marker := range issueReference.FindAllString(key, -1) {
		number := marker[strings.LastIndexAny(marker, "#/")+1:]
		if slices.Contains(issueReference.FindAllString(text, -1), marker) ||
			slices.Contains(issueReference.FindAllString(text, -1), "#"+number) {
			return true
		}
	}
	return false
}

func exactChainNamed(text, key string) bool {
	if key == "" {
		return false
	}
	identifier := func(char byte) bool {
		return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-' || char == '/'
	}
	for offset := 0; offset < len(text); {
		at := strings.Index(text[offset:], key)
		if at < 0 {
			return false
		}
		at += offset
		end := at + len(key)
		if (at == 0 || !identifier(text[at-1])) && (end == len(text) || !identifier(text[end])) {
			return true
		}
		offset = end
	}
	return false
}

func resumeGroupChain(ctx context.Context, tx *sql.Tx, groupID, text string, unmentioned bool, now time.Time) (relayChain, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,chain_key,last_assistant_id FROM group_relay_chains WHERE group_id=? AND status='stopped' ORDER BY id`, groupID)
	if err != nil {
		return relayChain{}, false, err
	}
	var all, matched, exact []relayChain
	for rows.Next() {
		var chain relayChain
		if err := rows.Scan(&chain.ID, &chain.Key, &chain.LastAssistantID); err != nil {
			rows.Close()
			return relayChain{}, false, err
		}
		all = append(all, chain)
		if exactChainNamed(text, chain.Key) {
			exact = append(exact, chain)
		}
		if chainNamed(text, chain.Key) {
			matched = append(matched, chain)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return relayChain{}, false, err
	}
	if len(exact) != 0 {
		matched = exact
	}
	var chosen relayChain
	if len(matched) == 1 {
		chosen = matched[0]
	} else if unmentioned && len(all) == 1 {
		chosen = all[0]
	} else {
		return relayChain{}, unmentioned && len(all) > 1, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE group_relay_chains SET status='active',hop_count=0,idle_hops=0,updated_at=? WHERE id=?`, nowText(now), chosen.ID)
	return chosen, false, err
}

func (s *Store) groupWakeContext(ctx context.Context, wake BrainWake) (groupID, messageID, chainKey string, err error) {
	messageID = strings.TrimPrefix(wake.TaskKey, "group:")
	if !strings.HasPrefix(wake.TaskKey, "group:") {
		err = s.db.QueryRowContext(ctx, `SELECT g.group_id,g.message_id,g.chain_key
			FROM task_group_context g JOIN tasks t ON t.task_id=g.task_id WHERE g.task_id=? AND t.assistant_id=? AND t.source='group'`,
			wake.TaskKey, wake.AssistantID).Scan(&groupID, &messageID, &chainKey)
		return
	}
	err = s.db.QueryRowContext(ctx, `SELECT group_id,chain_key FROM group_message_context WHERE message_id=?`, messageID).Scan(&groupID, &chainKey)
	return
}

func (s *Store) groupWakePosted(ctx context.Context, wakeID string) bool {
	if wakeID == "" {
		return false
	}
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM group_posts WHERE wake_id=?`, wakeID).Scan(&exists)
	return err == nil && exists > 0
}

func (s *Store) groupTaskWakeSuspended(ctx context.Context, wake BrainWake) (bool, error) {
	if strings.HasPrefix(wake.TaskKey, "group:") || strings.HasPrefix(wake.TaskKey, "authorization:") {
		return false, nil
	}
	var suspended bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM task_group_context g
		JOIN tasks t ON t.task_id=g.task_id
		JOIN group_relay_chains c ON c.group_id=g.group_id AND c.chain_key=g.chain_key
		WHERE t.task_id=? AND t.assistant_id=? AND t.source='group' AND c.status='stopped')`,
		wake.TaskKey, wake.AssistantID).Scan(&suspended)
	return suspended, err
}

func (s *Store) saveTaskOrigin(ctx context.Context, task Task, groupID, chainKey string, originMessageIDs ...string) error {
	groupMessageID := task.SourceMessageID
	if len(originMessageIDs) != 0 {
		groupMessageID = originMessageIDs[0]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upsertTask(ctx, tx, task); err != nil {
		return err
	}
	if groupID != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO task_group_context(task_id,group_id,message_id,chain_key)
			VALUES(?,?,?,?) ON CONFLICT(task_id) DO UPDATE SET group_id=excluded.group_id,message_id=excluded.message_id,chain_key=excluded.chain_key`,
			task.ID, groupID, groupMessageID, chainKey)
	} else if task.Source == "conversation" {
		_, err = tx.ExecContext(ctx, `DELETE FROM task_group_context WHERE task_id=?`, task.ID)
	}
	if err != nil {
		return err
	}
	return s.changed(tx.Commit())
}
