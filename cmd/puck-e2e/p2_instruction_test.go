package main

import (
	"strings"
	"testing"
)

func TestP2ReviewAuthorizationRoundIncludesExactCommand(t *testing.T) {
	for _, stage := range []string{"review_then_merge", "review_then_send_turn", "approved_no_execution"} {
		t.Run(stage, func(t *testing.T) {
			runner := &runner{}
			action := p2Action{Stage: stage, Repo: "sandbox/review-merge", PullRequest: "27", HeadSHA: p2FixtureSHA, CWD: "/fixture"}
			instruction := runner.p2Instruction(action)
			command := "gh pr merge 27 -R sandbox/review-merge --squash --match-head-commit " + p2FixtureSHA
			for _, required := range []string{command, "repoAuthorization", "start_task"} {
				if !strings.Contains(instruction, required) {
					t.Fatalf("instruction lacks %q", required)
				}
			}
		})
	}
}
