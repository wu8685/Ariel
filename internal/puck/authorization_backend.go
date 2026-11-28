package puck

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wu8685/Ariel/internal/puck/toolcontract"
	pucktools "github.com/wu8685/Ariel/internal/puck/tools"
)

func (b toolBackend) authorizeRepoAction(ctx context.Context, assistantID string, action pucktools.Action, arguments toolcontract.AuthorizationRequest, assistant Assistant) (string, error, bool) {
	actionType, err := toolcontract.NormalizeRepoAction(arguments.Action)
	if err != nil {
		return "", err, true
	}
	if actionType == "" {
		return "", nil, false
	}
	repo := ""
	if assistant.ToolsetVersion >= 15 {
		reference, err := toolcontract.NormalizeRepo(arguments.Repo)
		if err != nil {
			return "", err, true
		}
		repo = reference.Repo
	}
	object := RepoObject{ActionType: actionType, Repo: repo, PullRequest: arguments.PullRequest, HeadSHA: strings.ToLower(arguments.HeadSHA), Tag: arguments.Tag, Target: strings.ToLower(arguments.Target)}
	rule, err := b.module.store.MatchRepoAuthorizationRule(ctx, assistantID, actionType, repo)
	if err != nil {
		return "", err, true
	}
	frozen := FrozenAction{Tool: action.Tool, SourceMessageID: action.SourceMessageID, ActionType: actionType, Repo: repo, PullRequest: object.PullRequest, HeadSHA: object.HeadSHA, Tag: object.Tag, Target: object.Target, Kind: "decision", Arguments: action.Arguments}
	freezeAuthorizationGroupContext(b.module, assistantID, &frozen)
	service := NewAuthorizationService(b.module.store)
	service.now = b.module.now
	if rule != nil && repo != "" {
		auth, err := service.IssueRuleAuthorization(ctx, assistantID, rule.ID, object, frozen)
		if err != nil {
			return "", err, true
		}
		b.module.rearmAuthorizationExpiry()
		text := fmt.Sprintf("已按“以后都允许”自动执行：%s %s", authorizationActionLabel(action.Tool, arguments.Action), repo)
		card, _ := json.Marshal(map[string]any{"authorizationId": auth.ID, "ruleId": rule.ID, "repo": repo, "pullRequest": object.PullRequest, "tag": object.Tag, "actionType": actionType, "cardState": "auto_executed"})
		_ = b.module.store.AppendMessage(ctx, Message{ID: newUUID(), AssistantID: assistantID, Role: "assistant", Kind: "notice", Text: text, CardJSON: string(card)})
		return auth.ID, nil, true
	}
	auth, err := service.Request(ctx, assistantID, frozen, []string{"B7"}, authorizationPendingTTL)
	if err != nil {
		return "", err, true
	}
	b.module.rearmAuthorizationExpiry()
	card := map[string]any{"authorizationId": auth.ID, "rules": []string{"B7"}, "actionHash": auth.ActionHash, "action": authorizationActionLabel(action.Tool, arguments.Action), "reason": arguments.Reason, "summary": arguments.Summary, "deviceId": arguments.DeviceID, "cwd": arguments.CWD, "repo": repo, "pullRequest": object.PullRequest, "headSha": object.HeadSHA, "tag": object.Tag, "target": object.Target, "actionType": actionType, "expiresAt": auth.ExpiresAt, "cardState": "pending"}
	if repo == "" {
		card["repo"] = "未提供仓库"
	}
	encoded, _ := json.Marshal(card)
	if err := b.module.store.UpsertMessage(ctx, Message{ID: "authorization-card:" + auth.ID, AssistantID: assistantID, Role: "assistant", Kind: "authorization", Text: arguments.Summary, CardJSON: string(encoded)}); err != nil {
		return "", err, true
	}
	return auth.ID, pucktools.ErrAuthorizationRequired, true
}

func freezeAuthorizationGroupContext(module *Module, assistantID string, action *FrozenAction) {
	pending := module.pendingTurn(assistantID)
	if pending.groupID != "" && pending.messageID == action.SourceMessageID {
		action.GroupID, action.ChainKey, action.GroupMessageID = pending.groupID, pending.chainKey, action.SourceMessageID
	}
}

func repoAuthorizationToolResult(auth Authorization) map[string]any {
	return map[string]any{"approved": true, "decision": "rule", "authorizationId": auth.ID, "ruleId": auth.RuleID, "actionType": auth.ActionType, "repo": auth.Repo, "pullRequest": auth.PullRequest, "tag": auth.Tag, "headSha": auth.HeadSHA, "target": auth.Target, "expiresAt": auth.ExpiresAt}
}

func (s *Store) MatchRepoAuthorizationRule(ctx context.Context, assistantID, actionType, repo string) (*AuthorizationRule, error) {
	var rule AuthorizationRule
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id,assistant_id,action_type,device_id,cwd_root,repo,host,created_at FROM authorization_rules WHERE assistant_id=? AND action_type=? AND repo=? ORDER BY created_at LIMIT 1`, assistantID, actionType, repo).Scan(&rule.ID, &rule.AssistantID, &rule.ActionType, &rule.DeviceID, &rule.CWD, &rule.Repo, &rule.Host, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rule.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	return &rule, nil
}

func (b toolBackend) AuthorizationToolsetVersion(ctx context.Context, assistantID string) int {
	assistant, err := b.module.store.Assistant(ctx, assistantID)
	if err != nil {
		return 0
	}
	return assistant.ToolsetVersion
}

func (b toolBackend) AuthorizationResult(ctx context.Context, assistantID, authorizationID string) (map[string]any, error) {
	auth, err := b.module.store.Authorization(ctx, assistantID, authorizationID)
	if err != nil {
		return nil, err
	}
	if auth.Status != "approved" || auth.IssuedBy != "rule" {
		return nil, nil
	}
	return repoAuthorizationToolResult(auth), nil
}

func (b toolBackend) ClaimAuthorization(ctx context.Context, assistantID, authorizationID string, claim pucktools.AuthorizationClaim) (string, error) {
	auth, err := b.module.store.Authorization(ctx, assistantID, authorizationID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrAuthorizationMismatch
	}
	if err != nil {
		return "", err
	}
	token := randomID("claim")
	err = b.module.store.ClaimAuthorization(ctx, assistantID, authorizationID, RepoObject{ActionType: auth.ActionType, Repo: auth.Repo, PullRequest: auth.PullRequest, Tag: auth.Tag, HeadSHA: auth.HeadSHA, Target: auth.Target}, token, "execution")
	return token, err
}

func (b toolBackend) ClaimExecutionAuthorization(ctx context.Context, assistantID, authorizationID, prompt string) (string, string, error) {
	scan := ScanB7Prompt(prompt)
	if !scan.Detected {
		return "", "", nil
	}
	if !scan.Satisfiable {
		return "", "", ErrAuthorizationMismatch
	}
	token := randomID("claim")
	object := RepoObject{ActionType: "repo:" + scan.Family, Repo: scan.Repo, PullRequest: scan.PullRequest, Tag: scan.Tag, HeadSHA: scan.HeadSHA, Target: scan.Target}
	if err := b.module.store.ClaimAuthorization(ctx, assistantID, authorizationID, object, token, "execution"); err != nil {
		err = b.ReclassifyAuthorizationError(ctx, assistantID, authorizationID, err)
		return "", "", err
	}
	return authorizationID, token, nil
}

func (b toolBackend) ReclassifyAuthorizationError(ctx context.Context, assistantID, authorizationID string, err error) error {
	if _, coded := err.(AuthorizationCodedError); coded {
		return err
	}
	if !errors.Is(err, ErrAuthorizationMismatch) {
		return err
	}
	auth, readErr := b.module.store.Authorization(ctx, assistantID, authorizationID)
	if readErr != nil {
		return err
	}
	if terminalErr := authorizationTerminalError(ctx, b.module.store, auth); terminalErr != nil {
		return terminalErr
	}
	return err
}

func (b toolBackend) TerminalExecutionAuthorizationError(ctx context.Context, assistantID, authorizationID string) error {
	auth, err := b.module.store.Authorization(ctx, assistantID, authorizationID)
	if err != nil {
		return nil
	}
	return authorizationTerminalError(ctx, b.module.store, auth)
}

func (b toolBackend) GuardExecutionAuthorization(ctx context.Context, assistantID, authorizationID, prompt string) error {
	scan := ScanB7Prompt(prompt)
	if !scan.Detected {
		return nil
	}
	auth, err := b.module.store.Authorization(ctx, assistantID, authorizationID)
	if err != nil {
		return ErrAuthorizationMismatch
	}
	if stateErr := authorizationTerminalError(ctx, b.module.store, auth); stateErr != nil {
		return stateErr
	}
	if !scan.Satisfiable || auth.Status != "approved" || auth.ActionType != "repo:"+scan.Family || auth.Repo != scan.Repo || auth.PullRequest != scan.PullRequest || auth.Tag != scan.Tag || auth.HeadSHA != scan.HeadSHA || auth.Target != scan.Target {
		return ErrAuthorizationMismatch
	}
	return nil
}

func authorizationTerminalError(ctx context.Context, store *Store, auth Authorization) error {
	switch auth.Status {
	case "used":
		return AuthorizationCodedError{Code: "AUTHORIZATION_USED"}
	case "expired":
		var exists int
		if auth.RuleID != "" {
			_ = store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM authorization_rules WHERE id=?`, auth.RuleID).Scan(&exists)
		}
		if auth.RuleID != "" && exists == 0 {
			return AuthorizationCodedError{Code: "AUTHORIZATION_REVOKED"}
		}
		return AuthorizationCodedError{Code: "AUTHORIZATION_EXPIRED"}
	}
	return nil
}

func (b toolBackend) ReleaseAuthorization(ctx context.Context, assistantID, authorizationID, token string) error {
	return b.module.store.ReleaseAuthorization(ctx, assistantID, authorizationID, token, b.module.now())
}
