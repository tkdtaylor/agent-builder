// Package publisher publishes verified executor branches as PR artifacts.
package publisher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

var (
	// ErrBlankBranch means a caller attempted publication without a branch.
	ErrBlankBranch = errors.New("publisher: blank branch")

	// ErrBlankRemote means a caller attempted publication without a remote.
	ErrBlankRemote = errors.New("publisher: blank remote")

	// ErrInvalidBranch means a caller supplied a disallowed, protected, or malformed git branch ref.
	ErrInvalidBranch = errors.New("publisher: invalid branch")

	// ErrInvalidRemote means a caller supplied a flag-shaped or invalid git remote name.
	ErrInvalidRemote = errors.New("publisher: invalid remote")
)

var allowedPublisherEnvVars = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"USER",
	"LOGNAME",
	"LANG",
	"LC_ALL",
	"LC_CTYPE",
	"XDG_CONFIG_HOME",
	"GH_CONFIG_DIR",
	"GH_HOST",
	"SSH_AUTH_SOCK",
	"SSL_CERT_FILE",
	"SSL_CERT_DIR",
	"HTTPS_PROXY",
	"HTTP_PROXY",
	"NO_PROXY",
	"https_proxy",
	"http_proxy",
	"no_proxy",
}

// Request describes one verified branch that should become a PR artifact.
type Request struct {
	Task     supervisor.Task
	Worktree string
	Branch   string
	Remote   string
}

// Result identifies the published PR artifact.
type Result struct {
	Branch string
	PRURL  string
	PRID   string
}

// Publisher is the fakeable publication seam.
type Publisher interface {
	Publish(context.Context, Request) (Result, error)
}

// GitHubCLIConfig configures the git/gh-backed publisher.
type GitHubCLIConfig struct {
	GitPath     string
	GHPath      string
	Worktree    string
	Remote      string
	GitToken    string
	GitHubToken string
}

// GitHubCLI publishes branches using git push and GitHub CLI PR commands.
type GitHubCLI struct {
	gitPath     string
	ghPath      string
	worktree    string
	remote      string
	gitToken    string
	gitHubToken string
}

// NewGitHubCLI returns a git/gh-backed branch publisher.
func NewGitHubCLI(config GitHubCLIConfig) *GitHubCLI {
	gitPath := strings.TrimSpace(config.GitPath)
	if gitPath == "" {
		gitPath = "git"
	}
	ghPath := strings.TrimSpace(config.GHPath)
	if ghPath == "" {
		ghPath = "gh"
	}
	return &GitHubCLI{
		gitPath:     gitPath,
		ghPath:      ghPath,
		worktree:    strings.TrimSpace(config.Worktree),
		remote:      strings.TrimSpace(config.Remote),
		gitToken:    config.GitToken,
		gitHubToken: config.GitHubToken,
	}
}

// Publish pushes the branch and returns an existing OPEN PR or a newly-created PR artifact.
func (p *GitHubCLI) Publish(ctx context.Context, request Request) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	request.Worktree = firstNonBlank(request.Worktree, p.worktree)
	request.Remote = firstNonBlank(request.Remote, p.remote)
	request.Branch = strings.TrimSpace(request.Branch)
	if request.Branch == "" {
		return Result{}, ErrBlankBranch
	}
	if err := validateBranch(request.Branch); err != nil {
		return Result{}, err
	}
	if request.Remote == "" {
		return Result{}, ErrBlankRemote
	}
	if strings.HasPrefix(request.Remote, "-") {
		return Result{}, fmt.Errorf("%w: %q", ErrInvalidRemote, request.Remote)
	}

	if _, err := p.run(ctx, request.Worktree, p.gitPath, "check-ref-format", "--branch", request.Branch); err != nil {
		return Result{}, fmt.Errorf("%w %q: %w", ErrInvalidBranch, request.Branch, err)
	}

	if _, err := p.run(ctx, request.Worktree, p.gitPath, "-c", "core.hooksPath=/dev/null", "push", request.Remote, "--", request.Branch); err != nil {
		return Result{}, fmt.Errorf("publisher: git push branch %s: %w", request.Branch, err)
	}

	if output, err := p.run(ctx, request.Worktree, p.ghPath, "pr", "view", "--head", request.Branch, "--json", "url,number,state"); err == nil {
		if openResult, ok := parseOpenPRView(request.Branch, output); ok {
			return openResult, nil
		}
	}

	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("publisher: context cancelled before gh pr create for branch %s: %w", request.Branch, err)
	}

	output, err := p.run(ctx, request.Worktree, p.ghPath, "pr", "create", "--head", request.Branch, "--fill")
	if err != nil {
		return Result{}, fmt.Errorf("publisher: gh pr create for branch %s: %w", request.Branch, err)
	}
	return resultFromOutput(request.Branch, output), nil
}

func validateBranch(branch string) error {
	normalized := branch
	if strings.HasPrefix(strings.ToLower(normalized), "refs/heads/") {
		normalized = normalized[len("refs/heads/"):]
	}
	if branch == "@" ||
		strings.EqualFold(branch, "main") ||
		strings.EqualFold(branch, "master") ||
		strings.EqualFold(branch, "HEAD") ||
		strings.EqualFold(normalized, "main") ||
		strings.EqualFold(normalized, "master") ||
		strings.EqualFold(normalized, "HEAD") {
		return fmt.Errorf("%w: protected or reserved target %q", ErrInvalidBranch, branch)
	}
	if strings.HasPrefix(branch, "-") ||
		strings.HasPrefix(branch, "+") ||
		strings.HasPrefix(branch, ":") ||
		strings.HasPrefix(branch, "/") ||
		strings.HasPrefix(branch, ".") ||
		strings.HasSuffix(branch, "/") ||
		strings.HasSuffix(branch, ".") {
		return fmt.Errorf("%w: %q", ErrInvalidBranch, branch)
	}
	if strings.Contains(branch, "..") ||
		strings.Contains(branch, "//") ||
		strings.Contains(branch, "@{") {
		return fmt.Errorf("%w: %q", ErrInvalidBranch, branch)
	}
	for _, r := range branch {
		if r <= 0x20 || r == 0x7f {
			return fmt.Errorf("%w: control or whitespace character in %q", ErrInvalidBranch, branch)
		}
		switch r {
		case '~', '^', ':', '?', '*', '[', '\\':
			return fmt.Errorf("%w: forbidden ref character %q in %q", ErrInvalidBranch, r, branch)
		}
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("%w: invalid component %q in %q", ErrInvalidBranch, part, branch)
		}
	}
	return nil
}

type ghPRView struct {
	URL    string `json:"url"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

func parseOpenPRView(branch, output string) (Result, bool) {
	var view ghPRView
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &view); err != nil {
		return Result{}, false
	}
	if strings.TrimSpace(view.State) != "OPEN" {
		return Result{}, false
	}
	var res Result
	if strings.TrimSpace(view.URL) != "" {
		res = resultFromOutput(branch, view.URL)
	} else {
		res = Result{Branch: branch}
	}
	if res.PRID == "" && view.Number > 0 {
		res.PRID = strconv.Itoa(view.Number)
	}
	if res.PRURL == "" && res.PRID == "" {
		return Result{}, false
	}
	return res, true
}

func (p *GitHubCLI) run(ctx context.Context, worktree, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if strings.TrimSpace(worktree) != "" {
		cmd.Dir = worktree
	}
	cmd.Env = p.commandEnv()

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	output := stdout.String() + stderr.String()
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, Redact(output, p.secrets()))
	}
	return Redact(stdout.String(), p.secrets()), nil
}

func (p *GitHubCLI) commandEnv() []string {
	env := make([]string, 0, len(allowedPublisherEnvVars)+5)
	for _, key := range allowedPublisherEnvVars {
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
		}
	}
	env = append(env, "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1")
	if p.gitToken != "" {
		env = append(env, "GIT_TOKEN="+p.gitToken)
	}
	if p.gitHubToken != "" {
		env = append(env, "GH_TOKEN="+p.gitHubToken, "GITHUB_TOKEN="+p.gitHubToken)
	}
	return env
}

func (p *GitHubCLI) secrets() []string {
	return []string{p.gitToken, p.gitHubToken}
}

func resultFromOutput(branch, output string) Result {
	output = strings.TrimSpace(output)
	result := Result{Branch: branch}
	if output == "" {
		return result
	}
	for _, field := range strings.Fields(output) {
		if parsed, err := url.Parse(field); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			result.PRURL = field
			result.PRID = prIDFromURL(field)
			return result
		}
	}
	result.PRID = firstLine(output)
	return result
}

func prIDFromURL(raw string) string {
	re := regexp.MustCompile(`/pull/([0-9]+)(?:$|[?#])`)
	matches := re.FindStringSubmatch(raw)
	if len(matches) == 2 {
		return matches[1]
	}
	return ""
}

func firstLine(output string) string {
	line, _, _ := strings.Cut(output, "\n")
	return strings.TrimSpace(line)
}

func firstNonBlank(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// Redact replaces configured secret values in externally-visible text.
func Redact(text string, secrets []string) string {
	redacted := text
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		redacted = strings.ReplaceAll(redacted, secret, "[REDACTED]")
	}
	return redacted
}
