package puck

import (
	"strings"
	"testing"
)

func authorizationEnvelopeInstruction(t *testing.T, version int, auth Authorization) string {
	t.Helper()
	lines := strings.Split(authorizationEnvelope(Assistant{ID: "fixture-assistant", ToolsetVersion: version}, auth), "\n")
	if len(lines) < 3 {
		t.Fatal("authorization envelope lacks an instruction line")
	}
	return lines[2]
}

func TestIssue103AuthorizationEnvelopeWordingByDecision(t *testing.T) {
	merge := Authorization{ID: "fixture-merge-auth", ActionType: "repo:squash_merge", Repo: "owner/repo", PullRequest: 27, HeadSHA: fixtureSHA}
	tag := Authorization{ID: "fixture-tag-auth", ActionType: "repo:create_tag", Repo: "owner/repo", Tag: "v1.2.3", Target: strings.Repeat("a", 40)}
	for _, decision := range []string{"approve_once", "approve_always"} {
		t.Run("merge-"+decision, func(t *testing.T) {
			auth := merge
			auth.Decision = decision
			instruction := authorizationEnvelopeInstruction(t, 15, auth)
			for _, required := range []string{"Walk 已批准", "本回合立即执行一次", "send_turn", "start_task", "repoAuthorization 设为 " + auth.ID, "owner/repo", "#27", fixtureSHA, "-R", "--squash", "--match-head-commit", "不要再调用 request_authorization", "不要只回复确认", "汇报结果"} {
				if !strings.Contains(instruction, required) {
					t.Errorf("approved instruction lacks %q: %s", required, instruction)
				}
			}
			for _, forbidden := range []string{"不得执行", "拒绝或过期"} {
				if strings.Contains(instruction, forbidden) {
					t.Errorf("approved instruction still contains %q: %s", forbidden, instruction)
				}
			}
		})
	}
	t.Run("tag-approve_once", func(t *testing.T) {
		auth := tag
		auth.Decision = "approve_once"
		instruction := authorizationEnvelopeInstruction(t, 15, auth)
		for _, required := range []string{"本回合立即执行一次", "repoAuthorization 设为 " + auth.ID, "v1.2.3", "-R", "--target", auth.Target} {
			if !strings.Contains(instruction, required) {
				t.Errorf("approved tag instruction lacks %q: %s", required, instruction)
			}
		}
		if strings.Contains(instruction, "--squash") || strings.Contains(instruction, "不得执行") {
			t.Errorf("approved tag instruction has merge or reject wording: %s", instruction)
		}
	})
	for _, decision := range []string{"reject", "expired"} {
		t.Run("merge-"+decision, func(t *testing.T) {
			auth := merge
			auth.Decision = decision
			instruction := authorizationEnvelopeInstruction(t, 15, auth)
			for _, required := range []string{auth.ID, "不得执行", "向 Walk 说明"} {
				if !strings.Contains(instruction, required) {
					t.Errorf("%s instruction lacks %q: %s", decision, required, instruction)
				}
			}
			for _, forbidden := range []string{"立即执行", "send_turn", "start_task", "repoAuthorization"} {
				if strings.Contains(instruction, forbidden) {
					t.Errorf("%s instruction contains execute wording %q: %s", decision, forbidden, instruction)
				}
			}
		})
	}
	for _, decision := range []string{"approve_once", "approve_always", "reject", "expired"} {
		t.Run("toolset14-"+decision, func(t *testing.T) {
			auth := merge
			auth.Decision = decision
			instruction := authorizationEnvelopeInstruction(t, 14, auth)
			if !strings.Contains(instruction, "工具集 14") {
				t.Errorf("toolset 14 instruction changed: %s", instruction)
			}
			for _, forbidden := range []string{"repoAuthorization", "立即执行", "send_turn"} {
				if strings.Contains(instruction, forbidden) {
					t.Errorf("toolset 14 instruction contains %q: %s", forbidden, instruction)
				}
			}
		})
	}
}
