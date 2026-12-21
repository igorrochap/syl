package testutil

import "testing"

func TestClaudeProjectSlug(t *testing.T) {
	tests := []struct {
		path string
		want string
	}{
		{path: "/tmp/claude project", want: "-tmp-claude-project"},
		{path: "/Users/test/account_2", want: "-Users-test-account-2"},
	}
	for _, test := range tests {
		t.Run(test.path, func(t *testing.T) {
			if got := ClaudeProjectSlug(test.path); got != test.want {
				t.Fatalf("ClaudeProjectSlug(%q) = %q, want %q", test.path, got, test.want)
			}
		})
	}
}
