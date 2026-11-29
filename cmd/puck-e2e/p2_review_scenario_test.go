package main

import "testing"

func TestP2ReviewMergeAcceptsAuthorizedStartTaskOrSendTurn(t *testing.T) {
	for _, test := range []struct {
		name                string
		authorizationTasks int
		reviewTasks        int
		want                bool
	}{
		{name: "independent start task", authorizationTasks: 1, reviewTasks: 1, want: true},
		{name: "send turn reuses review task", authorizationTasks: 0, reviewTasks: 1, want: true},
		{name: "missing review and execution task", want: false},
		{name: "duplicate execution tasks", authorizationTasks: 2, reviewTasks: 1, want: false},
		{name: "too many authorization tasks for send turn", authorizationTasks: 2, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := p2ReviewMergeExecutionPath(test.authorizationTasks, test.reviewTasks); got != test.want {
				t.Fatalf("path accepted=%v want=%v", got, test.want)
			}
		})
	}
}
