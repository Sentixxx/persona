package node

import "testing"

// Read-only commands are classified without executing them. The positive cases cover command names used as data,
// document/Wiki reads with output formatting, and literal wrappers. The negative cases pin the fail-closed boundary.
func TestLarkReadonlyASTClassification(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{name: "lookup and process text", command: `which lark-cli; type lark-cli; ps -eo pid,args | grep -F 'lark-cli' | head -5`, cards: 0},
		{name: "quoted argument", command: `printf '%s\n' 'lark-cli im +messages-send --text example' | grep -F lark-cli`, cards: 0},
		{name: "heredoc text", command: "cat > /tmp/readonly-gate-note.md <<'EOF'\nlark-cli docs +create --title example\nEOF", cards: 0},
		{name: "Python string literal", command: `python3 -c 'import json,sys; row=json.loads(sys.stdin.read()); print("lark-cli", len(row))'`, cards: 0},
		{name: "Python f-string literal", command: `python3 -c 'import sys; print(f"lark-cli rows: {len(sys.stdin.readlines())}")'`, cards: 0},
		{name: "Python heredoc f-string literal", command: "python3 - <<'EOF'\nimport sys\nprint(f'lark-cli rows: {len(sys.stdin.readlines())}')\nEOF", cards: 0},
		{name: "Python f-string escaped braces", command: `python3 -c 'import sys; print(f"lark-cli {{not-code}} {len(sys.stdin.readlines())}")'`, cards: 0},
		{name: "document fetch formatting", command: `lark-cli docs +fetch --doc-id example | jq -c .data | head -20`, cards: 0},
		{name: "document search formatting", command: `lark-cli docs +search --query example | grep -F example | tail -5`, cards: 0},
		{name: "Wiki spaces formatting", command: `lark-cli wiki spaces list | jq -c .data`, cards: 0},
		{name: "Wiki nodes formatting", command: `lark-cli wiki nodes list --space-id example | head -20`, cards: 0},
		{name: "wrapped absolute CLI", command: `env NO_COLOR=1 nice -n 5 timeout 30 /usr/local/bin/lark-cli docs +fetch --doc-id example | jq .`, cards: 0},
		{name: "safe Python output formatting", command: `lark-cli docs +fetch --doc-id example | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"])'`, cards: 0},
		{name: "ripgrep output formatting", command: `lark-cli docs +fetch --doc-id example | rg -F example`, cards: 0},
		{name: "safe sed output formatting", command: `lark-cli docs +fetch --doc-id example | sed -n '1,20p'`, cards: 0},
		{name: "safe awk output formatting", command: `lark-cli docs +fetch --doc-id example | awk '{print $1}'`, cards: 0},

		{name: "direct send", command: `lark-cli im +messages-send --chat-id oc_example --text hello`, cards: 1},
		{name: "document update of unknown risk", command: `lark-cli docs +update --doc example --markdown hello`, cards: 1},
		{name: "unknown subcommand", command: `lark-cli docs +not-a-real-read --doc-id example`, cards: 1},
		{name: "variable executable", command: `$CMD docs +fetch --doc-id example`, cards: 1},
		{name: "variable subcommand", command: `lark-cli docs "$SUB" --doc-id example`, cards: 1},
		{name: "pipeline second stage send", command: `lark-cli docs +fetch --doc-id example | lark-cli im +messages-send --text hello`, cards: 1},
		{name: "pipeline nested shell send", command: `lark-cli docs +fetch --doc-id example | sh -c 'lark-cli im +messages-send --text hello'`, cards: 1},
		{name: "pipeline Python process send", command: `lark-cli docs +fetch --doc-id example | python3 -c 'import subprocess; subprocess.run(["lark-cli", "im", "+messages-send"])'`, cards: 1},
		{name: "pipeline Python os system send", command: `lark-cli docs +fetch --doc-id example | python3 -c 'import os; os.system("lark-cli im +messages-send")'`, cards: 1},
		{name: "pipeline ripgrep preprocessor send", command: `lark-cli docs +fetch --doc-id example | rg --pre 'lark-cli im +messages-send --text hello'`, cards: 1},
		{name: "pipeline ripgrep hostname command send", command: `lark-cli docs +fetch --doc-id example | rg --hostname-bin 'lark-cli im +messages-send --text hello'`, cards: 1},
		{name: "and send", command: `lark-cli docs +fetch --doc-id example && lark-cli im +messages-send --text hello`, cards: 1},
		{name: "command substitution send", command: `result=$(lark-cli im +messages-send --text hello); printf '%s' "$result"`, cards: 1},
		{name: "backtick send", command: "printf '%s' `lark-cli im +messages-send --text hello`", cards: 1},
		{name: "eval send", command: `eval 'lark-cli im +messages-send --text hello'`, cards: 1},
		{name: "nested zsh send", command: `zsh -c 'lark-cli im +messages-send --text hello'`, cards: 1},
		{name: "exec send", command: `exec lark-cli im +messages-send --text hello`, cards: 1},
		{name: "xargs send", command: `printf '%s\n' oc_example | xargs lark-cli im +messages-send --text hello`, cards: 1},
		{name: "sed execute send", command: `lark-cli docs +fetch --doc-id example | sed -n 'e lark-cli im +messages-send --text hello'`, cards: 1},
		{name: "awk system send", command: `lark-cli docs +fetch --doc-id example | awk 'BEGIN { system("lark-cli im +messages-send --text hello") }'`, cards: 1},
		{name: "unparsed write", command: `lark-cli im +messages-send --text 'unterminated`, cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}

func TestLarkPythonFStringExpressionsRemainChecked(t *testing.T) {
	for _, tc := range []struct {
		name, command string
		cards         int
	}{
		{name: "module internals in expression", command: `python3 -c 'import sys; print(f"lark-cli {sys.modules}")'`, cards: 1},
		{name: "process capability in expression", command: `python3 -c 'import os; print(f"lark-cli {os.system}")'`, cards: 1},
		{name: "dynamic lookup in nested string expression", command: "python3 - <<'EOF'\nimport sys\nprint(f\"lark-cli {getattr(sys, 'modules')}\")\nEOF", cards: 1},
		{name: "nested replacement field stays fail closed", command: `python3 -c 'import sys; print(f"lark-cli {len([1,2]):{3}}")'`, cards: 1},
		{name: "conversion stays fail closed", command: `python3 -c 'import sys; print(f"lark-cli {len([1])!r}")'`, cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) { assertAssistantBypassClassification(t, tc.command, tc.cards) })
	}
}
