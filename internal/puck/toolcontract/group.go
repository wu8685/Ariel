package toolcontract

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

type PostGroupRequest struct {
	GroupID  string `json:"groupId"`
	Text     string `json:"text"`
	ChainKey string `json:"chainKey,omitempty"`
	Output   string `json:"output,omitempty"`
}

func groupDefinition() Definition {
	return Definition{
		Name:        "post_group",
		Description: "在自己加入的小组发言；用 @成员名称或 @助理标识接力。同一次唤醒只会成功发出一条消息，重复调用返回原结果。群唤醒及其任务结果只能向来源群发言，跨群返回 WAKE_GROUP_MISMATCH；chainKey 强制继承来源链，填写其它值也不会重置预算。没有群来源时可指定稳定的 issue 或 PR 标识；省略且无法唯一继承时，带有效 @ 的发言自动建链并计第 1 跳。普通私聊回合可向不同所属群发言，各群内分别幂等。output 如实填写本跳的新产出，没有则填 none。执行子会话不能使用此工具。",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"groupId", "text"},
			"properties": map[string]any{
				"groupId":  map[string]any{"type": "string"},
				"text":     map[string]any{"type": "string"},
				"chainKey": map[string]any{"type": "string"},
				"output":   map[string]any{"type": "string", "enum": []string{"none", "commit", "pr_state", "verdict"}},
			},
		},
	}
}

func DecodePostGroup(raw json.RawMessage) (PostGroupRequest, []FieldError) {
	var value PostGroupRequest
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		return value, []FieldError{{Field: "$", Reason: "invalid object", Expected: "groupId, text, optional chainKey and output"}}
	}
	var details []FieldError
	if strings.TrimSpace(value.GroupID) == "" || len(value.GroupID) > maxIDLength {
		details = append(details, FieldError{Field: "groupId", Reason: "invalid group", Expected: "nonempty group id"})
	}
	if strings.TrimSpace(value.Text) == "" || !utf8.ValidString(value.Text) || utf8.RuneCountInString(value.Text) > 4000 {
		details = append(details, FieldError{Field: "text", Reason: "invalid text length", Expected: "1–4000 Unicode code points"})
	}
	if value.Output == "" {
		value.Output = "none"
	}
	switch value.Output {
	case "none", "commit", "pr_state", "verdict":
	default:
		details = append(details, FieldError{Field: "output", Reason: "unknown output", Expected: "none, commit, pr_state or verdict"})
	}
	return value, details
}
