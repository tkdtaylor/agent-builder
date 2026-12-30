package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TC-190-05 (agent-cli send leg): agent-cli send uses a bounded HTTP client and
// scrubs the Telegram bot token from all stderr failure outputs.
func TestTC190_05_AgentCLISendRedactsBotTokenOnTransportFailure(t *testing.T) {
	const secretFragment = "SUPER_SECRET_BOT_TOKEN"
	const botToken = "999999:" + secretFragment

	keys, err := GenerateKeys()
	if err != nil {
		t.Fatalf("TC-190-05: GenerateKeys: %v", err)
	}
	keyfilePath := filepath.Join(t.TempDir(), "operator.json")
	if err := WriteKeyfile(keyfilePath, keys); err != nil {
		t.Fatalf("TC-190-05: WriteKeyfile: %v", err)
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	code := Main(Config{
		Args: []string{
			"send",
			"--keyfile", keyfilePath,
			"--token", botToken,
			"--base-url", "http://127.0.0.1:1",
			"--chat-id", "42",
			"status",
		},
		Stdout: &stdoutBuf,
		Stderr: &stderrBuf,
	})
	if code == ExitOK {
		t.Fatal("TC-190-05: expected non-zero exit code against unreachable 127.0.0.1:1")
	}

	gotErr := stderrBuf.String()
	if strings.Contains(gotErr, secretFragment) || strings.Contains(gotErr, botToken) {
		t.Fatalf("TC-190-05: agent-cli send leaked raw bot token on stderr: %q", gotErr)
	}
	if !strings.Contains(gotErr, "[REDACTED]") {
		t.Fatalf("TC-190-05: agent-cli send stderr missing [REDACTED] marker: %q", gotErr)
	}
}
