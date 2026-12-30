// Package runtime assembles the concrete Phase 0 run pipeline for the CLI.
package runtime

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/audit"
	"github.com/tkdtaylor/agent-builder/internal/executor"
	"github.com/tkdtaylor/agent-builder/internal/executor/ollamatoolset"
	"github.com/tkdtaylor/agent-builder/internal/gate"
	agentloop "github.com/tkdtaylor/agent-builder/internal/loop"
	"github.com/tkdtaylor/agent-builder/internal/policy"
	branchpub "github.com/tkdtaylor/agent-builder/internal/publisher"
	"github.com/tkdtaylor/agent-builder/internal/recipe"
	_ "github.com/tkdtaylor/agent-builder/internal/recipe/agentbuilderworker"
	_ "github.com/tkdtaylor/agent-builder/internal/recipe/docsfix"
	_ "github.com/tkdtaylor/agent-builder/internal/recipe/generaltask"
	"github.com/tkdtaylor/agent-builder/internal/registry"
	"github.com/tkdtaylor/agent-builder/internal/router"
	"github.com/tkdtaylor/agent-builder/internal/sandbox"
	"github.com/tkdtaylor/agent-builder/internal/sandbox/execsandbox"
	"github.com/tkdtaylor/agent-builder/internal/sandbox/podman"
	"github.com/tkdtaylor/agent-builder/internal/secrets"
	"github.com/tkdtaylor/agent-builder/internal/supervisor"
	"github.com/tkdtaylor/agent-builder/internal/tasksource"
	"github.com/tkdtaylor/agent-builder/internal/vault"
)

const (
	EnvTaskRoot            = "AGENT_BUILDER_TASK_ROOT"
	EnvWorktree            = "AGENT_BUILDER_WORKTREE"
	EnvClaudeCLI           = "AGENT_BUILDER_CLAUDE_CLI"
	EnvExecBoxLauncher     = "AGENT_BUILDER_EXEC_BOX_LAUNCHER"
	EnvExecSandboxBin      = "AGENT_BUILDER_EXEC_SANDBOX_BIN"
	EnvEgressAllowlistFile = "EXEC_BOX_EGRESS_ALLOWLIST"
	EnvRunRecord           = "AGENT_BUILDER_RUN_RECORD"
	EnvAuditRecord         = "AGENT_BUILDER_AUDIT_RECORD"
	EnvAuditBin            = "AGENT_BUILDER_AUDIT_BIN"
	EnvRunTimeout          = "AGENT_BUILDER_RUN_TIMEOUT"
	EnvMaxAttempts         = "AGENT_BUILDER_MAX_ATTEMPTS"
	EnvPublishRemote       = "AGENT_BUILDER_PUBLISH_REMOTE"
	EnvGitCLI              = "AGENT_BUILDER_GIT_CLI"
	EnvGitHubCLI           = "AGENT_BUILDER_GH_CLI"
	EnvGitToken            = "AGENT_BUILDER_GIT_TOKEN"
	EnvGitHubToken         = "AGENT_BUILDER_GITHUB_TOKEN"
	EnvRecipeName          = "AGENT_BUILDER_RECIPE"
	EnvGoalSpec            = "AGENT_BUILDER_GOAL_SPEC"
	EnvOutputFile          = "AGENT_BUILDER_OUTPUT_FILE"

	// Vault wiring (ADR 036, task 066). Vault is opt-in: when EnvVaultBin is
	// unset, vault wiring is skipped and the old env-forwarding behavior holds.
	EnvVaultBin       = "AGENT_BUILDER_VAULT_BIN"
	EnvVaultSocket    = "AGENT_BUILDER_VAULT_SOCKET"
	EnvVaultStorePath = "AGENT_BUILDER_VAULT_STORE_PATH"

	// Policy gate (ADR 038, task 072). The policy gate is opt-in: when
	// EnvPolicyBin is unset, the decide call is skipped entirely and the run
	// proceeds exactly as before (zero regression).
	EnvPolicyBin    = "AGENT_BUILDER_POLICY_BIN"
	EnvPolicySocket = "AGENT_BUILDER_POLICY_SOCKET"
	EnvPolicyRisk   = "AGENT_BUILDER_POLICY_RISK"
	// EnvPolicyAllow is the optional deployment base allow (comma-separated) for
	// the orchestrate path (ADR 055 seam 1, task 122). It INTERSECTS the
	// plan-derived allow set (Plan.AllowedResources): the policy daemon serving a
	// plan's decisions is launched with effectiveAllow(plan, base). The deployment
	// can only NARROW (intersect), never widen, what a plan authorizes. Unset (or
	// whitespace-only) means no narrowing — the full plan-derived set is used.
	EnvPolicyAllow = "AGENT_BUILDER_POLICY_ALLOW"

	// defaultPolicyRisk is the static context.risk value sent in the AuthZEN
	// decide request when AGENT_BUILDER_POLICY_RISK is unset (ADR 038).
	defaultPolicyRisk = "low"

	// Checkpoint signing (ADR 037, task 068). Checkpoint is opt-in: when
	// EnvAuditCheckpointKey is unset, checkpoint creation is skipped.
	EnvAuditCheckpointKey       = "AGENT_BUILDER_AUDIT_CHECKPOINT_KEY"
	EnvAuditCheckpointLogID     = "AGENT_BUILDER_AUDIT_CHECKPOINT_LOG_ID"
	EnvAuditCheckpointOut       = "AGENT_BUILDER_AUDIT_CHECKPOINT_OUT"
	EnvAuditCheckpointPublicKey = "AGENT_BUILDER_AUDIT_CHECKPOINT_PUBLIC_KEY"

	// EnvSandboxRuntime is the removed Phase 0 srt selector. It is retained only
	// to detect and reject a stale value loudly (ADR 021, decision 2).
	EnvSandboxRuntime = "AGENT_BUILDER_SANDBOX_RUNTIME"

	// Router quota state persistence (ADR 043, task 162). Optional: when unset,
	// the router's Usage/Availability state is in-memory only and resets on every
	// process invocation (pre-task behavior, byte-for-byte unchanged). When set,
	// resolveExecutor loads the file before the first Select and Run saves it
	// after the dispatch's RecordDispatch/OnGateFailure calls complete, so a
	// budgeted entry's accumulated quota state survives across successive
	// `run`/`orchestrate` process invocations.
	EnvRouterStatePath = "AGENT_BUILDER_ROUTER_STATE_PATH"

	// defaultExecBoxLauncher is the standard Podman execution-box launcher path.
	defaultExecBoxLauncher = "containment/execution-box/run.sh"
)

// Config is the explicit runtime configuration used by agent-builder run.
type Config struct {
	TaskRoot         string
	Worktree         string
	ClaudeCLI        string
	ClaudeToken      string
	ClaudeOAuthToken string
	ExecBoxLauncher  string
	ExecSandboxBin   string
	RunRecordPath    string
	AuditRecordPath  string
	AuditBin         string
	RunTimeout       time.Duration
	MaxAttempts      int
	MaxAttemptsSet   bool
	PublishRemote    string
	GitCLI           string
	GitHubCLI        string
	GitToken         string
	GitHubToken      string
	RecipeName       string
	GoalSpec         string
	OutputFile       string
	Completer        executor.Completer
	Executor         supervisor.Executor

	// DispatchedTask is set by the orchestrate dispatch path (ADR 055 seam 2, task 119).
	// When non-nil, Run uses this single task as the worker's goal instead of
	// calling the recipe's file-based GoalSourceFactory (which would read task files
	// from TaskRoot). The single-task `run` subcommand leaves this nil, preserving
	// its existing file-discovery behaviour unchanged.
	DispatchedTask *supervisor.Task

	// OnRequireApproval is an optional hook (ADR 065, task 170) fired from Run's
	// policy-gate require_approval branch, with the dispatched task and the halt
	// reason, BEFORE Run returns nil. It lets a caller (the orchestrator, when a
	// RunStore is configured) persist a pending approval and pause further dispatch,
	// without changing Run's existing return contract (REQ-073-01 unmodified). Nil
	// for the single-task `run` subcommand: the require_approval path is byte-for-byte
	// unchanged. Only fired for require_approval, never for a genuine deny.
	OnRequireApproval func(task supervisor.Task, reason string)

	// Vault wiring (ADR 036, task 066). VaultBin empty => vault disabled.
	VaultBin       string
	VaultSocket    string
	VaultStorePath string

	// Policy gate (ADR 038, task 072). PolicyBin empty => policy gate disabled.
	PolicyBin    string
	PolicySocket string
	PolicyRisk   string

	// Checkpoint signing (ADR 037, task 068). AuditCheckpointKey empty => disabled.
	AuditCheckpointKey       string // path to Ed25519 PEM signing key
	AuditCheckpointLogID     string // stable log identifier for the checkpoint
	AuditCheckpointOut       string // path for checkpoint JSON output (empty = stdout)
	AuditCheckpointPublicKey string // path to Ed25519 PEM public key (task 069 consume)

	// Router quota state persistence (ADR 043, task 162). Empty => disabled: the
	// router's Usage/Availability state stays in-memory only, exactly as before
	// this task (additive, opt-in, never a default-on behavior change).
	RouterStatePath string

	// AuditSink is an optional pre-constructed audit.Sink injected by the
	// orchestrate dispatch path (ADR 067, task 188). When non-nil, Run uses it
	// directly instead of constructing a separate BlockSink from AuditRecordPath,
	// so concurrent workers serialize onto the single shared fleet audit chain.
	AuditSink audit.Sink

	// EgressAllowlist configures explicit host:port entries permitted for
	// sandboxed command execution and policy evaluation (task 187). When nil,
	// Run loads entries from EXEC_BOX_EGRESS_ALLOWLIST or an egress.allowlist
	// file co-located with ExecBoxLauncher when present.
	EgressAllowlist []string

	// sandboxRunner is populated internally by Run with a late-bound sandbox.Runner
	// so executors built during initial selection and router escalation dispatch
	// every command through the active containment runner, tier, limits, and wiring.
	sandboxRunner sandbox.Runner
}

// seamConfigAdapter wraps Config to implement recipe.SeamConfig (ADR 044, task 077).
// This avoids the Go limitation where a type can't have both a field and method of the same name.
type seamConfigAdapter struct {
	config *Config
}

func (a *seamConfigAdapter) TaskRoot() string      { return a.config.TaskRoot }
func (a *seamConfigAdapter) PublishRemote() string { return a.config.PublishRemote }
func (a *seamConfigAdapter) GitToken() string      { return a.config.GitToken }
func (a *seamConfigAdapter) GitHubToken() string   { return a.config.GitHubToken }
func (a *seamConfigAdapter) GitCLI() string        { return a.config.GitCLI }
func (a *seamConfigAdapter) GitHubCLI() string     { return a.config.GitHubCLI }
func (a *seamConfigAdapter) Worktree() string      { return a.config.Worktree }
func (a *seamConfigAdapter) GoalSpec() string      { return a.config.GoalSpec }
func (a *seamConfigAdapter) OutputFile() string    { return a.config.OutputFile }

// RunFromEnv builds and runs one configured Phase 0 pipeline from environment
// variables. The optional writer receives a short user-visible run summary.
//
// ctx is threaded into Run → Supervisor.Run so a cancellation propagates to the
// in-box loop's run-loop (ADR 054 §5, task 116). The single-task CLI path passes
// context.Background(); the orchestrate path passes the per-goal cancel context.
func RunFromEnv(ctx context.Context, stdout io.Writer) error {
	config, err := ConfigFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	return Run(ctx, config, stdout)
}

// ConfigFromEnv reads the explicit run configuration contract from getenv.
// Token retrieval is delegated to a getenv-backed SecretSource so that the
// token read-sites are abstracted behind the secrets.SecretSource seam (task 065).
// Vault token brokering (task 066) is opt-in at Run time via AGENT_BUILDER_VAULT_BIN;
// it does not change config parsing - the git/GitHub tokens are still read here and
// handed to vault inside Run when vault is enabled.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	return configFromEnvWithSource(getenv, getenvSecretSource(getenv), false)
}

// BaseConfigFromEnv reads the shared runtime configuration for control-plane
// startup (orchestrate and daemon). It validates deprecated srt, provider
// credentials, RunTimeout, MaxAttempts, and optional egress allowlist files at
// startup while allowing coding-only TaskRoot, Worktree, and PublishRemote to
// remain unset until individual workers are dispatched via Run (task 192).
func BaseConfigFromEnv(getenv func(string) string) (Config, error) {
	return configFromEnvWithSource(getenv, getenvSecretSource(getenv), true)
}

// configFromEnvWithSource is the internal implementation shared by
// ConfigFromEnv and BaseConfigFromEnv.
func configFromEnvWithSource(getenv func(string) string, src secrets.SecretSource, allowRepoLess bool) (Config, error) {
	// The rented srt selector was removed by ADR 021. A stale non-empty value
	// must fail loudly rather than be silently ignored (decision 2).
	if strings.TrimSpace(getenv(EnvSandboxRuntime)) != "" {
		return Config{}, fmt.Errorf("run config: %s was removed by the Podman containment swap (ADR 021); unset it - containment now runs through %s", EnvSandboxRuntime, defaultExecBoxLauncher)
	}

	authToken, oauthToken := src.ProviderToken()
	gitToken, githubToken := src.PublisherTokens()

	recipeName := strings.TrimSpace(getenv(EnvRecipeName))
	if recipeName == "" {
		recipeName = "coding-agent"
	}

	config := Config{
		TaskRoot:         cleanPath(getenv(EnvTaskRoot)),
		Worktree:         cleanPath(getenv(EnvWorktree)),
		ClaudeCLI:        strings.TrimSpace(getenv(EnvClaudeCLI)),
		ClaudeToken:      authToken,
		ClaudeOAuthToken: oauthToken,
		ExecBoxLauncher:  cleanPath(getenv(EnvExecBoxLauncher)),
		ExecSandboxBin:   cleanPath(getenv(EnvExecSandboxBin)),
		RunRecordPath:    cleanPath(getenv(EnvRunRecord)),
		AuditRecordPath:  cleanPath(getenv(EnvAuditRecord)),
		AuditBin:         strings.TrimSpace(getenv(EnvAuditBin)),
		RunTimeout:       0, // will be set below
		MaxAttempts:      0, // will be set below
		PublishRemote:    strings.TrimSpace(getenv(EnvPublishRemote)),
		GitCLI:           strings.TrimSpace(getenv(EnvGitCLI)),
		GitHubCLI:        strings.TrimSpace(getenv(EnvGitHubCLI)),
		GitToken:         gitToken,
		GitHubToken:      githubToken,
		RecipeName:       recipeName,
		VaultBin:         cleanPath(getenv(EnvVaultBin)),
		VaultSocket:      cleanPath(getenv(EnvVaultSocket)),
		VaultStorePath:   cleanPath(getenv(EnvVaultStorePath)),

		PolicyBin:    cleanPath(getenv(EnvPolicyBin)),
		PolicySocket: cleanPath(getenv(EnvPolicySocket)),
		PolicyRisk:   strings.TrimSpace(getenv(EnvPolicyRisk)),

		AuditCheckpointKey:       cleanPath(getenv(EnvAuditCheckpointKey)),
		AuditCheckpointLogID:     strings.TrimSpace(getenv(EnvAuditCheckpointLogID)),
		AuditCheckpointOut:       cleanPath(getenv(EnvAuditCheckpointOut)),
		AuditCheckpointPublicKey: cleanPath(getenv(EnvAuditCheckpointPublicKey)),

		RouterStatePath: cleanPath(getenv(EnvRouterStatePath)),
		GoalSpec:        strings.TrimSpace(getenv(EnvGoalSpec)),
		OutputFile:      cleanPath(getenv(EnvOutputFile)),
	}
	if config.ClaudeCLI == "" {
		config.ClaudeCLI = "claude"
	}
	if config.ExecBoxLauncher == "" {
		config.ExecBoxLauncher = defaultExecBoxLauncher
	}
	if config.GitCLI == "" {
		config.GitCLI = "git"
	}
	if config.GitHubCLI == "" {
		config.GitHubCLI = "gh"
	}

	isCompleter := isCompleterRecipe(config.RecipeName)

	if !allowRepoLess {
		if !isCompleter && config.TaskRoot == "" {
			return Config{}, missingConfig(EnvTaskRoot)
		}
		if !isCompleter && config.Worktree == "" {
			return Config{}, missingConfig(EnvWorktree)
		}
	}

	if err := resolveAndValidateCredentials(getenv, src, &config, isCompleter); err != nil {
		return Config{}, err
	}
	if !allowRepoLess && config.PublishRemote == "" {
		if isCompleter {
			config.PublishRemote = "artifact://local"
		} else {
			return Config{}, missingConfig(EnvPublishRemote)
		}
	}

	timeoutRaw := strings.TrimSpace(getenv(EnvRunTimeout))
	if timeoutRaw == "" {
		return Config{}, missingConfig(EnvRunTimeout)
	}
	timeout, err := time.ParseDuration(timeoutRaw)
	if err != nil {
		return Config{}, fmt.Errorf("run config: invalid %s %q: %w", EnvRunTimeout, timeoutRaw, err)
	}
	config.RunTimeout = timeout

	attemptsRaw := strings.TrimSpace(getenv(EnvMaxAttempts))
	if attemptsRaw == "" {
		return Config{}, missingConfig(EnvMaxAttempts)
	}
	attempts, err := strconv.Atoi(attemptsRaw)
	if err != nil {
		return Config{}, fmt.Errorf("run config: invalid %s %q: %w", EnvMaxAttempts, attemptsRaw, err)
	}
	if attempts < 0 {
		return Config{}, fmt.Errorf("run config: invalid %s %q: %w", EnvMaxAttempts, attemptsRaw, agentloop.ErrNegativeMaxAttempts)
	}
	config.MaxAttempts = attempts
	config.MaxAttemptsSet = true

	if allowlistFile := cleanPath(getenv(EnvEgressAllowlistFile)); allowlistFile != "" {
		entries, err := parseEgressAllowlistFile(allowlistFile)
		if err != nil {
			return Config{}, fmt.Errorf("run config: invalid %s %q: %w", EnvEgressAllowlistFile, allowlistFile, err)
		}
		config.EgressAllowlist = entries
	}

	return config, nil
}

// resolveAndValidateCredentials enforces the runtime provider-credential contract:
//   - Chains DiskOAuthSecretSource (via getenv("HOME")) as a fallback when Claude
//     credentials are needed and both env vars are empty.
//   - Skips the Anthropic-token requirement whenever at least one enabled registry
//     entry is local/subscription (SecretRef == "") or is a non-Claude cloud entry
//     whose required SecretRef resolves via src.NamedProviderToken (or Vault).
func resolveAndValidateCredentials(getenv func(string) string, src secrets.SecretSource, config *Config, isCompleter bool) error {
	entries, regErr := registry.LoadFromGetenv(getenv)
	hasEntries := regErr == nil && len(entries) > 0

	needsClaude := !hasEntries
	hasSatisfiedNonClaudeOrLocal := false
	var missingNamedSecretErr error

	if hasEntries {
		for _, entry := range entries {
			if entry.SecretRef == "" {
				hasSatisfiedNonClaudeOrLocal = true
				continue
			}
			if entry.Harness == registry.HarnessClaudeCLI {
				needsClaude = true
				continue
			}
			if config.VaultBin != "" {
				hasSatisfiedNonClaudeOrLocal = true
				continue
			}
			if _, err := src.NamedProviderToken(entry.SecretRef); err == nil {
				hasSatisfiedNonClaudeOrLocal = true
			} else if missingNamedSecretErr == nil {
				envVarName := secrets.EnvSecretPrefix + strings.ToUpper(strings.ReplaceAll(entry.SecretRef, "-", "_"))
				missingNamedSecretErr = fmt.Errorf("run config: missing secret %s for enabled entry %q", envVarName, entry.ID)
			}
		}
	}

	if needsClaude && strings.TrimSpace(config.ClaudeToken) == "" && strings.TrimSpace(config.ClaudeOAuthToken) == "" {
		diskSrc := secrets.NewDiskOAuthSecretSourceWithHome(getenv("HOME"))
		chained := secrets.NewChainedSecretSource(src, diskSrc)
		config.ClaudeToken, config.ClaudeOAuthToken = chained.ProviderToken()
	}

	if isCompleter || hasSatisfiedNonClaudeOrLocal {
		return nil
	}
	if needsClaude {
		if strings.TrimSpace(config.ClaudeToken) == "" && strings.TrimSpace(config.ClaudeOAuthToken) == "" {
			return fmt.Errorf("run config: missing at least one of %s or %s", executor.ClaudeCLIAuthEnv, executor.ClaudeCLIOAuthEnv)
		}
		return nil
	}
	if missingNamedSecretErr != nil {
		return missingNamedSecretErr
	}
	return nil
}

// init registers the coding-agent recipe at startup.
func init() {
	recipe.Register("coding-agent", newCodingAgentRecipe)
}

// newCodingAgentRecipe is the factory that constructs the coding-agent Recipe.
// It returns factory functions that will construct the real seams at assembly time (ADR 044, task 077).
func newCodingAgentRecipe() (recipe.Recipe, error) {
	// GoalSourceFactory: constructs a tasksource.Source from config at assembly time.
	goalSourceFactory := func(cfg recipe.SeamConfig) (supervisor.GoalSource, error) {
		return tasksource.New(os.DirFS(cfg.TaskRoot()), tasksource.DefaultRoadmapPath, tasksource.DefaultTaskDirs...), nil
	}

	// ResultSinkFactory: constructs a GitHub publisher wrapped in a ResultSink adapter.
	resultSinkFactory := func(cfg recipe.SeamConfig) (supervisor.ResultSink, error) {
		pub := branchpub.NewGitHubCLI(branchpub.GitHubCLIConfig{
			GitPath:     cfg.GitCLI(),
			GHPath:      cfg.GitHubCLI(),
			Worktree:    cfg.Worktree(),
			Remote:      cfg.PublishRemote(),
			GitToken:    cfg.GitToken(),
			GitHubToken: cfg.GitHubToken(),
		})
		return &publisherAdapter{pub}, nil
	}

	return recipe.New(
		goalSourceFactory,
		recipe.RoutingSpec{MinCapability: 1, SensitivityHint: recipe.SensitivitySensitive},
		newProductionGateFactory,
		resultSinkFactory,
		nil,
	), nil
}

// publisherAdapter wraps internal/publisher.GitHubCLI to satisfy supervisor.ResultSink.
// This adapter is required because the concrete publisher lives in internal/publisher and
// supervisor cannot import it (F-003 invariant).
type publisherAdapter struct {
	pub *branchpub.GitHubCLI
}

func (a *publisherAdapter) Publish(ctx context.Context, req supervisor.PublishRequest) (supervisor.PublishResult, error) {
	// Translate supervisor.PublishRequest to publisher.Request.
	pubReq := branchpub.Request{
		Task:     req.Task,
		Worktree: req.Worktree,
		Branch:   req.Branch,
		Remote:   req.Remote,
	}
	// Call the publisher.
	pubRes, err := a.pub.Publish(ctx, pubReq)
	if err != nil {
		return supervisor.PublishResult{}, err
	}
	// Translate publisher.Result to supervisor.PublishResult.
	return supervisor.PublishResult{
		Branch: pubRes.Branch,
		PRURL:  pubRes.PRURL,
		PRID:   pubRes.PRID,
	}, nil
}

// resultSinkAdapter wraps supervisor.ResultSink to satisfy branchpub.Publisher.
// This is the reverse adapter: converts the seam interface back to the concrete interface
// for use in the retryingInBoxLoop, which predates the seam abstraction and still uses
// the branchpub.Publisher interface directly.
type resultSinkAdapter struct {
	sink       supervisor.ResultSink
	mu         sync.Mutex
	lastResult supervisor.PublishResult
	hasResult  bool
}

func (a *resultSinkAdapter) Publish(ctx context.Context, req branchpub.Request) (branchpub.Result, error) {
	// Translate branchpub.Request to supervisor.PublishRequest.
	seamReq := supervisor.PublishRequest{
		Task:     req.Task,
		Worktree: req.Worktree,
		Branch:   req.Branch,
		Remote:   req.Remote,
	}
	// Call the sink.
	seamRes, err := a.sink.Publish(ctx, seamReq)
	if err != nil {
		return branchpub.Result{}, err
	}
	a.mu.Lock()
	a.lastResult = seamRes
	a.hasResult = true
	a.mu.Unlock()
	// Translate supervisor.PublishResult to branchpub.Result.
	return branchpub.Result{
		Branch: seamRes.Branch,
		PRURL:  seamRes.PRURL,
		PRID:   seamRes.PRID,
	}, nil
}

func (a *resultSinkAdapter) lastPublishResult() (supervisor.PublishResult, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.lastResult, a.hasResult
}

func isCompleterRecipe(recipeName string) bool {
	r, err := recipe.SelectRecipe(recipeName)
	return err == nil && r.BlockWiring != nil && r.BlockWiring["executor_mode"] == "completer"
}

func filterCompleterCatalog(raw *registry.Catalog) *registry.Catalog {
	filtered := registry.NewCatalog()
	for _, entry := range raw.ListEntries() {
		if executor.SupportsCompleter(entry.Harness) {
			filtered.RegisterEntry(entry)
		}
	}
	return filtered
}

// newProductionGateFactory wraps newProductionGate to match the GateFactory signature.
func newProductionGateFactory() supervisor.Gate {
	gate, _ := newProductionGate()
	return gate
}

// defaultClaudeEntryID is the synthetic registry entry the runtime injects when
// no AGENT_BUILDER_REGISTRY_* entries are configured. It preserves the original
// task-077 behavior (route the coding-agent recipe to the Claude CLI executor
// built from Config) so existing single-provider deployments are zero-drift: the
// router selects this one entry and the runtime builds the Claude executor from
// Config exactly as the old stub did.
const defaultClaudeEntryID = "claude-default"

// buildCatalog is the seam runtime.Run uses to obtain the executor catalog. The
// production implementation reads AGENT_BUILDER_REGISTRY_* via
// registry.LoadFromEnv and synthesizes the default Claude entry when none are
// configured. Tests override it to inject a fake catalog (empty, or multi-entry)
// without setting process env vars.
var buildCatalog = func(config Config) (*registry.Catalog, error) {
	entries, err := registry.LoadFromEnv()
	if err != nil {
		return nil, fmt.Errorf("run: load executor registry: %w", err)
	}

	catalog := registry.NewCatalog()
	if len(entries) == 0 {
		// No registry entries configured: synthesize the default Claude entry so
		// the coding-agent recipe still routes to Claude (zero-drift with the
		// task-077 stub). The runtime builds the concrete executor from Config -
		// the entry only carries the routing attributes the router selects on.
		catalog.RegisterEntry(defaultClaudeEntry(config))
		return catalog, nil
	}
	for _, e := range entries {
		catalog.RegisterEntry(e)
	}
	return catalog, nil
}

// defaultClaudeEntry constructs the synthetic single-provider Claude entry. It is
// the cheapest possible eligible entry at the base capability tier so the router
// always selects it when it is the only entry. CapabilityTier 1 matches the
// coding-agent recipe's MinCapability floor.
func defaultClaudeEntry(_ Config) registry.RegistryEntry {
	return registry.RegistryEntry{
		ID:             defaultClaudeEntryID,
		Harness:        registry.HarnessClaudeCLI,
		CapabilityTier: 1,
		CostWeight:     1,
		Availability:   registry.Availability{Status: registry.AvailStatusAvailable},
	}
}

// dispatchRecordingExecutor wraps a concrete supervisor.Executor so every call
// to Run records exactly one Router.RecordDispatch(entryID) call for the entry
// that built it, unconditionally of the attempt's outcome (task 161, the
// AVAILABILITY axis's proactive half - distinct from task 160's quality-axis
// OnGateFailure escalation). RecordDispatch is called BEFORE delegating to the
// wrapped executor so it fires even when the underlying Run itself errors.
//
// It is constructed once per concrete executor build (resolveExecutor's initial
// Select and newRouterEscalationHook's re-Select on gate failure) and then reused
// unchanged across every RetryingLoop attempt that dispatches to that same
// executor - including the graceful-degradation branch where the hook returns
// the CurrentExecutor unmodified - so RecordDispatch fires exactly once per
// attempt, never zero and never more than once.
type dispatchRecordingExecutor struct {
	router  *router.Router
	entryID string
	next    supervisor.Executor
}

func (e *dispatchRecordingExecutor) Run(ctx context.Context, t supervisor.Task) (supervisor.Result, error) {
	e.router.RecordDispatch(e.entryID)
	return e.next.Run(ctx, t)
}

// recordDispatchWrap wraps exec in a dispatchRecordingExecutor bound to r and
// entryID, the single helper both resolveExecutor and newRouterEscalationHook
// call after building a concrete executor for an entry (task 161).
func recordDispatchWrap(r *router.Router, entryID string, exec supervisor.Executor) supervisor.Executor {
	return &dispatchRecordingExecutor{router: r, entryID: entryID, next: exec}
}

// resolveExecutor resolves a recipe's RoutingSpec to a concrete
// supervisor.Executor via the real registry+router (ADR 043). It builds the
// catalog (buildCatalog), filters to completer-capable entries when the active
// recipe runs in completer mode (task 192), constructs a Router over it, and asks
// the router to Select the cheapest eligible entry at sufficient capability.
func resolveExecutor(spec recipe.RoutingSpec, config Config) (supervisor.Executor, registry.RegistryEntry, *router.Router, error) {
	catalog, err := buildCatalog(config)
	if err != nil {
		return nil, registry.RegistryEntry{}, nil, err
	}
	if isCompleterRecipe(config.RecipeName) {
		catalog = filterCompleterCatalog(catalog)
	}

	r := router.New(catalog)
	if config.RouterStatePath != "" {
		if err := r.LoadState(config.RouterStatePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, registry.RegistryEntry{}, nil, fmt.Errorf("run: load router state from %s=%q: %w", EnvRouterStatePath, config.RouterStatePath, err)
		}
	}
	entry, err := r.Select(toRouterSpec(spec))
	if err != nil {
		return nil, registry.RegistryEntry{}, nil, fmt.Errorf("run: resolve executor for routing spec (min_capability=%d): %w", spec.MinCapability, err)
	}

	exec, err := buildExecutorForEntry(entry, config)
	if err != nil {
		return nil, registry.RegistryEntry{}, nil, err
	}
	return recordDispatchWrap(r, entry.ID, exec), entry, r, nil
}

// newRouterEscalationHook builds the production EscalationHook closure that
// replaces agentloop.BootstrapEscalationHook on the live run/orchestrate
// dispatch path (task 160). It captures the retained *router.Router, the entry
// ID the initial Select returned, and the routing spec.
//
// On each failed non-terminal attempt the retry loop invokes the closure, which:
//   - records the current entry as gate-failed for this dispatch via
//     router.OnGateFailure (the QUALITY axis — ADR 043), then
//   - re-Selects the next-cheapest eligible entry that has not yet gate-failed
//     and builds its concrete executor via buildExecutorForEntry — wrapped in a
//     dispatchRecordingExecutor (task 161) so the newly selected entry's usage is
//     recorded too — tracking the new entry ID in the closure's own state, or
//   - when every eligible entry has gate-failed (router.ErrNoEligibleExecutor),
//     returns the CURRENT executor unchanged — graceful degradation matching
//     BootstrapEscalationHook's behavior for the remaining attempts, never a
//     hard error out of RetryingLoop.RunOnce. The current executor is already
//     wrapped from its own construction, so no re-wrap is needed here.
//
// The closure tracks currentEntryID itself (not derived from the opaque
// supervisor.Executor value) and stays in sync because RetryingLoop.RunOnce only
// ever advances currentExecutor from a previous return of this same closure.
func newRouterEscalationHook(r *router.Router, initialEntryID string, spec recipe.RoutingSpec, config Config) agentloop.EscalationHook {
	currentEntryID := initialEntryID
	routerSpec := toRouterSpec(spec)
	return func(request agentloop.EscalationRequest) (supervisor.Executor, error) {
		r.OnGateFailure(currentEntryID)
		next, err := r.Select(routerSpec)
		if err != nil {
			if errors.Is(err, router.ErrNoEligibleExecutor) {
				// Every eligible entry has gate-failed this dispatch: degrade
				// gracefully to the current executor for the remaining attempts.
				return request.CurrentExecutor, nil
			}
			return nil, fmt.Errorf("run: escalation re-select: %w", err)
		}
		exec, err := buildExecutorForEntry(next, config)
		if err != nil {
			return nil, err
		}
		currentEntryID = next.ID
		return recordDispatchWrap(r, next.ID, exec), nil
	}
}

// buildRetryPolicy resolves the recipe's RoutingSpec to a concrete executor +
// router and constructs the retry policy whose escalation hook climbs the
// router's quality ladder on each failed attempt (task 160). It returns the
// initial executor (used for the first attempt) alongside the policy.
//
// This is the single production wiring site: Run calls it (via
// buildRetryPolicyAndRouter, its router-returning superset), so a test that
// drives buildRetryPolicy + NewRetryingLoop exercises the exact router-backed
// escalation hook the live path uses (no dead wire). resolveExecutor runs here,
// before any sandbox creation, so an unresolvable routing spec still fails the
// run before a box is created or an audit event emitted.
func buildRetryPolicy(spec recipe.RoutingSpec, config Config) (agentloop.RetryPolicy, supervisor.Executor, error) {
	policy, exec, _, err := buildRetryPolicyAndRouter(spec, config)
	return policy, exec, err
}

// buildRetryPolicyAndRouter is buildRetryPolicy's superset: it additionally
// returns the *router.Router resolveExecutor constructed (task 162), so Run can
// call SaveState on it after the dispatch's RecordDispatch/OnGateFailure calls
// complete. buildRetryPolicy delegates to this function and discards the router
// for callers that don't need it (existing tests, unchanged).
func buildRetryPolicyAndRouter(spec recipe.RoutingSpec, config Config) (agentloop.RetryPolicy, supervisor.Executor, *router.Router, error) {
	if config.Executor != nil {
		escalate := func(request agentloop.EscalationRequest) (supervisor.Executor, error) {
			return request.CurrentExecutor, nil
		}
		policy, err := agentloop.NewRetryPolicy(config.MaxAttempts, escalate)
		if err != nil {
			return agentloop.RetryPolicy{}, nil, nil, fmt.Errorf("run config: invalid %s: %w", EnvMaxAttempts, err)
		}
		return policy, config.Executor, nil, nil
	}
	exec, entry, r, err := resolveExecutor(spec, config)
	if err != nil {
		return agentloop.RetryPolicy{}, nil, nil, err
	}
	escalate := newRouterEscalationHook(r, entry.ID, spec, config)
	policy, err := agentloop.NewRetryPolicy(config.MaxAttempts, escalate)
	if err != nil {
		return agentloop.RetryPolicy{}, nil, nil, fmt.Errorf("run config: invalid %s: %w", EnvMaxAttempts, err)
	}
	return policy, exec, r, nil
}

// toRouterSpec maps the recipe-leaf RoutingSpec to the router's equivalent value
// type. The two types are intentionally decoupled (the recipe leaf must not
// import the router); the assembler is the single site that bridges them.
func toRouterSpec(spec recipe.RoutingSpec) router.RoutingSpec {
	hint := router.SensitivityNone
	if spec.SensitivityHint == recipe.SensitivitySensitive {
		hint = router.SensitivitySensitive
	}
	return router.RoutingSpec{
		MinCapability:   spec.MinCapability,
		SensitivityHint: hint,
	}
}

// buildExecutorForEntry constructs the concrete supervisor.Executor for a
// selected registry entry.
//
// The synthetic default Claude entry is built from Config (CLI path + tokens)
// exactly as the task-077 stub did — this is the zero-drift path for
// single-provider deployments. All other entries are configured via the
// AGENT_BUILDER_REGISTRY_* env contract and are constructed through their
// harness adapter, with credentials brokered by the env-backed SecretSource.
//
// It is a package-level var so tests can inject fake executors keyed by entry ID
// (mirroring the buildCatalog seam) and assert WHICH executor served each retry
// attempt as the router-backed escalation hook climbs the ladder (task 160).
var buildExecutorForEntry = func(entry registry.RegistryEntry, config Config) (supervisor.Executor, error) {
	r, err := recipe.SelectRecipe(config.RecipeName)
	if err == nil && r.BlockWiring != nil && r.BlockWiring["executor_mode"] == "completer" {
		var comp executor.Completer
		if config.Completer != nil {
			comp = config.Completer
		} else {
			var cerr error
			comp, cerr = executor.CompleterForEntry(entry)
			if cerr != nil {
				return nil, cerr
			}
		}
		return executor.NewCompleterExecutor(entry, comp, config.Worktree), nil
	}

	if entry.ID == defaultClaudeEntryID {
		return executor.NewClaudeCLI(executor.ClaudeCLIConfig{
			CLIPath:    config.ClaudeCLI,
			Worktree:   config.Worktree,
			AuthToken:  config.ClaudeToken,
			OAuthToken: config.ClaudeOAuthToken,
			Runner:     config.sandboxRunner,
		}), nil
	}

	src := secrets.NewChainedSecretSource(secrets.NewEnvSecretSource(), secrets.NewDiskOAuthSecretSource())
	switch entry.Harness {
	case registry.HarnessClaudeCLI:
		return executor.NewClaudeCLIFromEntry(entry, src, config.Worktree).WithSandboxRunner(config.sandboxRunner), nil
	case registry.HarnessCodexCLI:
		return executor.NewCodexCLI(entry, src, config.Worktree).WithSandboxRunner(config.sandboxRunner), nil
	case registry.HarnessGeminiCLI:
		return executor.NewGeminiCLI(entry, src, config.Worktree).WithSandboxRunner(config.sandboxRunner), nil
	case registry.HarnessAntigravityCLI:
		return executor.NewAntigravityCLI(entry, src, config.Worktree).WithSandboxRunner(config.sandboxRunner), nil
	case registry.HarnessOllamaNative:
		toolset, err := ollamatoolset.NewToolSet(config.Worktree)
		if err != nil {
			return nil, fmt.Errorf("run: create ollama toolset: %w", err)
		}
		toolset.SetSandboxRunner(config.sandboxRunner)
		ollama, err := executor.NewOllamaNative(executor.OllamaNativeConfig{
			Endpoint:      entry.Endpoint,
			Model:         entry.ModelID,
			MaxIterations: 0, // Use default
			Worktree:      config.Worktree,
		}, toolset)
		if err != nil {
			return nil, fmt.Errorf("run: create ollama executor: %w", err)
		}
		return ollama, nil
	default:
		return nil, fmt.Errorf("run: entry %q names unknown harness driver %q", entry.ID, entry.Harness)
	}
}

// sandboxConfigurable is implemented by gates and executors that accept a
// sandbox.Runner for per-command containment (task 187).
type sandboxConfigurable interface {
	SetSandboxRunner(runner sandbox.Runner)
}

// boundSandboxRunner adapts a late-resolved sandbox.Runner + Limits + Tier +
// RunWiring so executors and gates constructed before vault/policy startup
// dispatch every command through the active containment configuration once
// Supervisor.Run begins (task 187).
type boundSandboxRunner struct {
	mu     sync.RWMutex
	runner sandbox.Runner
	limits sandbox.Limits
	tier   string
	wiring sandbox.RunWiring
}

var (
	_ sandbox.ContextRunner  = (*boundSandboxRunner)(nil)
	_ sandbox.WiringProvider = (*boundSandboxRunner)(nil)
)

func (b *boundSandboxRunner) bind(runner sandbox.Runner, limits sandbox.Limits, tier string, wiring sandbox.RunWiring) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.runner = runner
	b.limits = sandbox.Limits{
		WallClockTimeout: limits.WallClockTimeout,
		MemoryBytes:      limits.MemoryBytes,
		CPUCount:         limits.CPUCount,
		PidsLimit:        limits.PidsLimit,
		EgressAllowlist:  append([]string(nil), limits.EgressAllowlist...),
	}
	b.tier = tier
	b.wiring = sandbox.RunWiring{
		VaultSocket:   wiring.VaultSocket,
		SecretRefs:    append([]string(nil), wiring.SecretRefs...),
		InjectionMode: wiring.InjectionMode,
	}
}

func (b *boundSandboxRunner) ActiveWiring() sandbox.RunWiring {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return sandbox.RunWiring{
		VaultSocket:   b.wiring.VaultSocket,
		SecretRefs:    append([]string(nil), b.wiring.SecretRefs...),
		InjectionMode: b.wiring.InjectionMode,
	}
}

func (b *boundSandboxRunner) prepare(req sandbox.Request) (sandbox.Runner, sandbox.Request, error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.runner == nil {
		return nil, sandbox.Request{}, fmt.Errorf("run: sandbox runner invoked before containment binding")
	}
	merged := req
	if merged.Limits.WallClockTimeout == 0 && len(merged.Limits.EgressAllowlist) == 0 &&
		merged.Limits.MemoryBytes == 0 && merged.Limits.CPUCount == 0 && merged.Limits.PidsLimit == 0 {
		merged.Limits = sandbox.Limits{
			WallClockTimeout: b.limits.WallClockTimeout,
			MemoryBytes:      b.limits.MemoryBytes,
			CPUCount:         b.limits.CPUCount,
			PidsLimit:        b.limits.PidsLimit,
			EgressAllowlist:  append([]string(nil), b.limits.EgressAllowlist...),
		}
	}
	if merged.Tier == "" {
		merged.Tier = b.tier
	}
	if merged.Wiring.VaultSocket == "" && len(merged.Wiring.SecretRefs) == 0 && merged.Wiring.InjectionMode == "" {
		merged.Wiring = sandbox.RunWiring{
			VaultSocket:   b.wiring.VaultSocket,
			SecretRefs:    append([]string(nil), b.wiring.SecretRefs...),
			InjectionMode: b.wiring.InjectionMode,
		}
	}
	return b.runner, merged, nil
}

func (b *boundSandboxRunner) Run(req sandbox.Request) (sandbox.Result, int, error) {
	return b.RunContext(context.Background(), req)
}

func (b *boundSandboxRunner) RunContext(ctx context.Context, req sandbox.Request) (sandbox.Result, int, error) {
	runner, merged, err := b.prepare(req)
	if err != nil {
		return sandbox.Result{}, 0, err
	}
	return sandbox.RunContext(ctx, runner, merged)
}

func parseEgressAllowlistFile(path string) ([]string, error) {
	f, err := os.Open(path) //nolint:gosec // operator-supplied allowlist path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	seen := make(map[string]struct{})
	var entries []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		entry := strings.TrimSpace(line)
		if entry == "" {
			continue
		}
		norm := strings.ToLower(entry)
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func resolveRunEgressAllowlist(config Config) ([]string, error) {
	if len(config.EgressAllowlist) > 0 {
		return append([]string(nil), config.EgressAllowlist...), nil
	}
	if config.ExecBoxLauncher != "" {
		candidate := filepath.Join(filepath.Dir(config.ExecBoxLauncher), "egress.allowlist")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return parseEgressAllowlistFile(candidate)
		}
	}
	return nil, nil
}

// verifyGateExists asserts that the GateFactory is non-nil and produces a real,
// blocking gate. This runtime check complements the compile-time guarantee for
// human-authored recipes and provides defense-in-depth for generated recipes
// (ADR 042, task 078). It rejects any recipe that binds no real blocking gate.
func verifyGateExists(gateFactory recipe.GateFactory) error {
	if gateFactory == nil {
		return fmt.Errorf("runtime: gate assembly error: recipe's GateFactory is nil - a Recipe must have a real, blocking gate")
	}

	g := gateFactory()
	if g == nil {
		return fmt.Errorf("runtime: gate assembly error: GateFactory returned nil - gate must be a non-nil, blocking gate")
	}

	// Check if the gate implements the Blocker marker interface.
	blocker, ok := g.(gate.Blocker)
	if !ok {
		return fmt.Errorf("runtime: gate assembly error: gate does not implement the Blocker marker interface - gate must be a real, blocking gate")
	}

	// Verify the gate reports it is blocking (not a pass-through).
	if !blocker.Blocks() {
		return fmt.Errorf("runtime: gate assembly error: gate.Blocks() returned false - gate must be a real, blocking gate")
	}

	return nil
}

// Run dispatches at most one ready task through the concrete Phase 0 seams.
//
// ctx is the per-worker cancel context (ADR 054 §5, task 116): it is threaded into
// Supervisor.Run so a cancellation cancels the in-box loop via the run-loop's
// case <-ctx.Done(): arm (the same box.Kill/Teardown path the wall-clock timeout
// drives). The single-task CLI path passes context.Background() (no cancellation);
// the orchestrate dispatch path passes the goal's derived cancel context, so a
// `cancel <goalID>` tears down that goal's in-flight workers.
func Run(ctx context.Context, config Config, stdout io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if config.RecipeName == "" {
		config.RecipeName = "coding-agent"
	}
	if config.MaxAttempts == 0 && !config.MaxAttemptsSet {
		config.MaxAttempts = 1
	}

	// Select the recipe and check it exists before creating any sandbox.
	r, err := recipe.SelectRecipe(config.RecipeName)
	if err != nil {
		return fmt.Errorf("run: select recipe: %w", err)
	}

	isCompleterMode := r.BlockWiring != nil && r.BlockWiring["executor_mode"] == "completer"
	if isCompleterMode {
		if strings.TrimSpace(config.Worktree) == "" {
			tmpWorktree, err := os.MkdirTemp("", "agent-builder-general-*")
			if err != nil {
				return fmt.Errorf("run: create temporary worktree: %w", err)
			}
			defer func() {
				_ = os.RemoveAll(tmpWorktree)
			}()
			config.Worktree = tmpWorktree
		}
		if strings.TrimSpace(config.PublishRemote) == "" {
			config.PublishRemote = "artifact://local"
		}
	}

	if err := validatePaths(config); err != nil {
		return err
	}

	// Verify the recipe's GateFactory produces a real, blocking gate (ADR 042, task 078).
	// This assembly-time check fires before any sandbox.Create or supervisor construction,
	// rejecting any recipe that binds no real blocking gate.
	if err := verifyGateExists(r.GateFactory); err != nil {
		return err
	}

	// Assemble the four IO seams from the recipe's factories (ADR 044, task 077).
	// This is the thin assembler pattern: all construction flows through the recipe.
	seamConfig := &seamConfigAdapter{config: &config}

	// Goal source: if the orchestrate dispatch path seeded a DispatchedTask (ADR 055
	// seam 2, task 119), bypass the recipe's file-based GoalSourceFactory and yield
	// that one task directly. The single-task `run` subcommand always leaves
	// DispatchedTask nil, so its tasksource file-discovery path is unchanged.
	var goalSource supervisor.GoalSource
	if config.DispatchedTask != nil {
		goalSource = &singleTaskSource{task: *config.DispatchedTask}
	} else {
		goalSource, err = r.GoalSourceFactory(seamConfig)
		if err != nil {
			return fmt.Errorf("run: construct goal source: %w", err)
		}
	}

	resultSink, err := r.ResultSinkFactory(seamConfig)
	if err != nil {
		return fmt.Errorf("run: construct result sink: %w", err)
	}

	task, ok, err := goalSource.Next()
	if err != nil {
		return fmt.Errorf("run: pick task: %w", err)
	}
	if !ok {
		_, _ = fmt.Fprintln(stdout, "run idle: no ready task")
		return nil
	}

	boundRunner := &boundSandboxRunner{}
	config.sandboxRunner = boundRunner

	verifier := r.GateFactory()
	if configurable, ok := verifier.(sandboxConfigurable); ok {
		configurable.SetSandboxRunner(boundRunner)
	}

	// Resolve the recipe's RoutingSpec to a concrete executor via the real
	// registry+router (ADR 043, task 095) and construct the retry policy whose
	// escalation hook climbs the router's quality ladder on each gate failure
	// (task 160), replacing the constant BootstrapEscalationHook that always
	// retried the same executor. This runs BEFORE any sandbox creation and before
	// the audit sink is constructed, so an unresolvable routing spec (empty
	// registry / all entries exhausted) fails the run without creating a box or
	// emitting any audit event.
	policy, exec, rtr, err := buildRetryPolicyAndRouter(r.RoutingSpec, config)
	if err != nil {
		return err
	}

	// Select the run backend: if AGENT_BUILDER_EXEC_SANDBOX_BIN is set, use execsandbox
	// as the default; otherwise fall back to the Podman launcher.
	var runner sandbox.Runner
	var backendLabel string
	if config.ExecSandboxBin != "" {
		runner = execsandbox.New(config.ExecSandboxBin)
		backendLabel = "exec-sandbox"
	} else {
		runner = podman.NewWithLauncher(config.ExecBoxLauncher)
		backendLabel = "podman"
	}

	egressAllowlist, err := resolveRunEgressAllowlist(config)
	if err != nil {
		return fmt.Errorf("run config: resolve egress allowlist: %w", err)
	}

	// Vault token brokering (ADR 036, task 066). Opt-in: when AGENT_BUILDER_VAULT_BIN
	// is set, start a vault daemon, register tokens, and pass the resolved handles
	// + socket + injection_mode="proxy" through Request.Wiring.
	var wiring sandbox.RunWiring
	if config.VaultBin != "" {
		daemon, src, err := startVault(config)
		if err != nil {
			return err
		}
		defer func() { _ = daemon.Stop() }()
		wiring = sandbox.RunWiring{
			VaultSocket:   daemon.SocketPath,
			SecretRefs:    src.Handles(),
			InjectionMode: "proxy",
		}
	}

	limits := sandbox.Limits{
		WallClockTimeout: config.RunTimeout,
		EgressAllowlist:  egressAllowlist,
	}

	// Optional typed audit chain (task 041). When AGENT_BUILDER_AUDIT_RECORD is
	// set, the audit-trail binary must resolve and the path must be writable
	// BEFORE dispatch - auditing is never silently skipped when configured.
	// Construction happens here (before the policy gate) so that an audit_emit
	// obligation can emit a policy-decision event even when the gate denies (task 073).
	var auditSink audit.Sink
	if config.AuditSink != nil {
		auditSink = config.AuditSink
	} else if config.AuditRecordPath != "" {
		sink, err := newAuditSink(config)
		if err != nil {
			return err
		}
		auditSink = sink
	}

	// Policy gate (ADR 038, task 072). Opt-in: when AGENT_BUILDER_POLICY_BIN is
	// set, start a policy daemon and call decide BEFORE the box is created.
	var tierOverride string
	if config.PolicyBin != "" {
		outcome, err := decideGate(config, task, limits.EgressAllowlist, &wiring)
		if err != nil {
			return err
		}
		maybeEmitPolicyDecision(auditSink, task.ID, outcome)
		if !outcome.allowed {
			if config.TaskRoot != "" && config.DispatchedTask == nil {
				statusWriter := tasksource.NewStatusWriter(config.TaskRoot, tasksource.DefaultTaskDirs...)
				if _, werr := statusWriter.WriteStatus(task.ID, tasksource.WritableStatusNeedsHuman); werr != nil {
					return fmt.Errorf("run: %s: write needs-human status for task %s: %w", outcome.reason, task.ID, werr)
				}
			}
			if outcome.policyDecision == requireApprovalDecision && config.OnRequireApproval != nil {
				config.OnRequireApproval(task, outcome.reason)
			}
			// Preserve existing operator halt formatting in stdout.
			_, _ = fmt.Fprintf(stdout, "run halted: task %s \u2014 %s\n", task.ID, outcome.reason)
			return nil
		}
		tierOverride = outcome.tier
	}

	// Finalize the late-bound sandbox runner before box creation and Supervisor.Run
	// so every executor command (initial and escalated) and every command-backed
	// verification gate step dispatches through runner with the resolved Limits,
	// policy Tier, and Vault RunWiring (task 187).
	boundRunner.bind(runner, limits, tierOverride, wiring)

	skipContainerProbe := isCompleterMode && config.ExecSandboxBin == "" && (config.ExecBoxLauncher == "" || config.ExecBoxLauncher == defaultExecBoxLauncher)
	box := sandboxBox{
		runner:    runner,
		worktree:  config.Worktree,
		launcher:  config.ExecBoxLauncher,
		backend:   backendLabel,
		wiring:    wiring,
		tier:      tierOverride,
		limits:    limits,
		skipProbe: skipContainerProbe,
	}
	// Adapt the supervisor.ResultSink to the branchpub.Publisher interface for the loop.
	publisher := &resultSinkAdapter{sink: resultSink}

	var sw agentloop.StatusWriter = noopStatusWriter{}
	if config.TaskRoot != "" && config.DispatchedTask == nil {
		sw = tasksource.NewStatusWriter(config.TaskRoot, tasksource.DefaultTaskDirs...)
	}

	inBox := retryingInBoxLoop{
		executor:      exec,
		gate:          verifier,
		worktree:      config.Worktree,
		launcher:      config.ExecBoxLauncher,
		statusWriter:  sw,
		policy:        policy,
		publisher:     publisher,
		publishRemote: config.PublishRemote,
		publishSecrets: []string{
			config.GitToken,
			config.GitHubToken,
		},
	}

	options := []supervisor.Option{
		supervisor.WithTask(task),
		supervisor.WithContainmentBox(box),
		supervisor.WithInBoxLoop(inBox),
		supervisor.WithRunTimeout(config.RunTimeout),
	}
	if config.RunRecordPath != "" {
		options = append(options, supervisor.WithRunRecordPath(config.RunRecordPath))
	}
	if auditSink != nil {
		options = append(options, supervisor.WithSink(auditSink))
	}

	cs, err := newCheckpointSigner(config)
	if err != nil {
		return err
	}
	if cs != nil {
		options = append(options, supervisor.WithCheckpointSigner(cs))
	}

	runErr := supervisor.New(options...).Run(ctx)

	if config.RouterStatePath != "" && rtr != nil {
		if saveErr := rtr.MergeAndSaveState(config.RouterStatePath); saveErr != nil {
			if runErr != nil {
				return fmt.Errorf("run: %w (additionally failed to persist router state to %s=%q: %v)", runErr, EnvRouterStatePath, config.RouterStatePath, saveErr)
			}
			return fmt.Errorf("run: persist router state to %s=%q: %w", EnvRouterStatePath, config.RouterStatePath, saveErr)
		}
	}

	if runErr != nil {
		return runErr
	}
	_, _ = fmt.Fprintf(stdout, "run completed: task %s\n", task.ID)
	if isCompleterMode {
		if pubRes, ok := publisher.lastPublishResult(); ok {
			if pubRes.PRURL != "" {
				_, _ = fmt.Fprintf(stdout, "artifact output: %s\n", pubRes.PRURL)
			}
			if trimmed := strings.TrimSpace(pubRes.PRID); trimmed != "" {
				_, _ = fmt.Fprintf(stdout, "%s\n", trimmed)
			}
		}
	}
	return nil
}

// startVault starts the vault daemon and constructs a VaultSecretSource holding
// the resolved provider and git/GitHub token handles (ADR 036, task 066).
func startVault(config Config) (*vault.Daemon, *secrets.VaultSecretSource, error) {
	socketPath := config.VaultSocket
	cleanupDir := ""
	if socketPath == "" {
		dir, err := os.MkdirTemp("", "ab-vault-*")
		if err != nil {
			return nil, nil, fmt.Errorf("run: create vault socket dir: %w", err)
		}
		cleanupDir = dir
		socketPath = filepath.Join(dir, "vault.sock")
	}

	daemon := &vault.Daemon{
		BinPath:    config.VaultBin,
		SocketPath: socketPath,
		StorePath:  config.VaultStorePath,
		CleanupDir: cleanupDir,
	}
	if err := daemon.Start(context.Background()); err != nil {
		if cleanupDir != "" {
			_ = os.RemoveAll(cleanupDir)
		}
		return nil, nil, fmt.Errorf("run: start vault daemon: %w", err)
	}

	authTok := config.ClaudeToken
	oauthTok := config.ClaudeOAuthToken
	if authTok == "" && oauthTok == "" {
		authTok, oauthTok = secrets.NewEnvSecretSource().ProviderToken()
	}

	client := vault.NewClient(socketPath)
	src, err := secrets.NewVaultSecretSource(client, secrets.VaultSourceConfig{
		AuthToken:   authTok,
		OAuthToken:  oauthTok,
		GitToken:    config.GitToken,
		GitHubToken: config.GitHubToken,
	})
	if err != nil {
		_ = daemon.Stop()
		return nil, nil, fmt.Errorf("run: construct vault secret source: %w", err)
	}
	return daemon, src, nil
}

// policyTransportErrorReason classifies an ActionPolicyDecision audit event
// emitted because the policy Decide call failed (dial/timeout/parse/unknown
// decision) and agent-builder fail-closed to deny. It is a NEW Detail.Reason
// value, distinct from every other reason constant, so a fail-closed deny is
// distinguishable from a policy-authored deny in the audit chain (task 166).
const policyTransportErrorReason = "policy_transport_error"

// genuineDenyReason is the operator-facing halt reason for a policy-authored
// deny. It is byte-identical to the pre-task-166 string; the transport-failure
// reason must never equal it (task 166).
const genuineDenyReason = "policy: decision denied"

// newTransportFailureOutcome builds the gateOutcome for a Decide call that failed
// (dial/timeout/parse/unknown decision) and fail-closed to deny. The reason names
// the decide-call failure (distinct from genuineDenyReason), auditEmit is false
// (no obligation can exist in a response that never arrived), and transportFailure
// forces an unconditional, classified audit emission (task 166). decideErr's %v is
// safe here: policy.Decide's contract guarantees its errors carry no secret payload
// (dial/timeout/parse only), unlike internal/vault which guards secret VALUES.
func newTransportFailureOutcome(decideErr error, policyReason string) gateOutcome {
	return gateOutcome{
		allowed:          false,
		reason:           fmt.Sprintf("policy: decide call failed, fail-closed to deny: %v", decideErr),
		auditEmit:        false,
		policyDecision:   string(policy.DecisionDeny),
		policyReason:     policyReason,
		transportFailure: true,
		classifyReason:   policyTransportErrorReason,
	}
}

// requireApprovalDecision is the policy require_approval decision string, captured
// at package scope so Run (which has a local variable shadowing the policy import)
// can compare gateOutcome.policyDecision against it (task 170).
var requireApprovalDecision = string(policy.DecisionRequireApproval)

// gateOutcome is the result of the host-side policy decide gate.
type gateOutcome struct {
	allowed        bool   // true => proceed to box.Create; false => halt (deny/require_approval)
	reason         string // human-facing status reason when !allowed
	tier           string // tier_select obligation value ("" => no override)
	auditEmit      bool   // true => emit ActionPolicyDecision event (audit_emit obligation present)
	policyDecision string // raw policy engine decision string for the audit event
	policyReason   string // policy engine reason string for the audit event
	// transportFailure is true when the Decide call itself failed (dial/timeout/
	// parse/unknown-decision) and agent-builder fail-closed to deny. It forces an
	// unconditional ActionPolicyDecision emission (no obligation can exist in a
	// response that never arrived) and classifies the event's Detail.Reason.
	transportFailure bool
	// classifyReason is the audit Detail.Reason classification string set only for
	// a transport failure ("policy_transport_error"); empty on all normal paths.
	classifyReason string
}

// decideGate starts the policy daemon, builds the AuthZEN decide request, calls
// PolicyClient.Decide, and applies obligations (ADR 038, task 072).
//
// Ordering invariant (load-bearing): decideGate is called AFTER vault handle
// resolution (so the vault_injection_floor obligation can raise the
// already-resolved wiring.InjectionMode) and BEFORE sandboxBox.Create (so a deny
// stops the box from ever starting and the tier_select / floor obligations apply
// to the request the box will issue). It receives wiring by pointer and may
// raise wiring.InjectionMode in place — never lower it.
//
// Fail-closed: the client returns DecisionDeny on any transport/parse error
// (see internal/policy.Decide). decideGate routes on response.Decision, never on
// the error, so any failure halts dispatch rather than allowing it. The daemon
// is stopped before return in all paths.
func decideGate(config Config, task supervisor.Task, egressHosts []string, wiring *sandbox.RunWiring) (gateOutcome, error) {
	binPath, err := resolvePolicyBin(config.PolicyBin)
	if err != nil {
		return gateOutcome{}, err
	}

	socketPath := config.PolicySocket
	cleanupDir := ""
	if socketPath == "" {
		dir, err := os.MkdirTemp("", "ab-policy-*")
		if err != nil {
			return gateOutcome{}, fmt.Errorf("run: create policy socket dir: %w", err)
		}
		cleanupDir = dir
		socketPath = filepath.Join(dir, "policy.sock")
	}

	daemon := &policy.PolicyDaemon{
		BinPath:    binPath,
		SocketPath: socketPath,
		Allow:      egressHosts,
		CleanupDir: cleanupDir,
	}
	if err := daemon.Start(context.Background()); err != nil {
		if cleanupDir != "" {
			_ = os.RemoveAll(cleanupDir)
		}
		return gateOutcome{}, fmt.Errorf("run: start policy daemon: %w", err)
	}
	defer func() { _ = daemon.Stop() }()

	risk := config.PolicyRisk
	if risk == "" {
		risk = defaultPolicyRisk
	}

	req := policy.DecideRequest{
		Subject:  policy.Subject{Type: "agent", ID: "agent-builder"},
		Action:   policy.Action{Name: "run-task"},
		Resource: policy.Resource{Type: "task", ID: task.ID, Properties: policy.ResourceProperties{EgressHosts: egressHosts}},
		Context:  policy.DecideContext{Risk: risk},
	}

	// Decide is fail-closed: any error yields DecisionDeny. We deliberately route
	// on resp.Decision (not the error) so an error path halts dispatch, but we now
	// capture the error so a transport/parse failure is distinguishable from a
	// policy-authored deny in both the halt message and the audit trail (task 166).
	resp, decideErr := policy.NewClient(socketPath).Decide(req)

	// A transport/parse/unknown-decision failure fail-closed to deny. The response
	// never arrived, so no obligation (including audit_emit) can be present: emit
	// the ActionPolicyDecision event UNCONDITIONALLY and give it a distinct reason
	// and classification. This returns before the decision switch (task 166).
	if decideErr != nil {
		return newTransportFailureOutcome(decideErr, resp.Context.Reason), nil
	}

	// Apply obligations regardless of decision shape; on allow they take effect,
	// on deny they are inert (the box never starts).
	tier := policy.TierSelect(resp.Obligations)
	wiring.InjectionMode = policy.RaiseInjectionFloor(wiring.InjectionMode, resp.Obligations)
	auditEmit := policy.AuditEmit(resp.Obligations)
	policyReason := resp.Context.Reason

	switch resp.Decision {
	case policy.DecisionAllow:
		if !sandbox.ValidTier(tier) {
			return gateOutcome{
				allowed:        false,
				reason:         fmt.Sprintf("policy: tier_select obligation names unknown tier %q", tier),
				auditEmit:      auditEmit,
				policyDecision: string(policy.DecisionAllow),
				policyReason:   policyReason,
			}, nil
		}
		return gateOutcome{
			allowed:        true,
			tier:           tier,
			auditEmit:      auditEmit,
			policyDecision: string(policy.DecisionAllow),
			policyReason:   policyReason,
		}, nil
	case policy.DecisionRequireApproval:
		// require_approval: needs-human path with a status reason distinct from deny.
		// The box does NOT start; runtime.Run returns nil (valid terminal outcome).
		return gateOutcome{
			allowed:        false,
			reason:         "policy: requires human approval",
			auditEmit:      auditEmit,
			policyDecision: string(policy.DecisionRequireApproval),
			policyReason:   policyReason,
		}, nil
	default:
		// deny and any fail-closed deny.
		return gateOutcome{
			allowed:        false,
			reason:         genuineDenyReason,
			auditEmit:      auditEmit,
			policyDecision: string(policy.DecisionDeny),
			policyReason:   policyReason,
		}, nil
	}
}

// resolvePolicyBin resolves the policy-engine binary path: an explicit
// AGENT_BUILDER_POLICY_BIN value (validated executable on $PATH) takes
// precedence, otherwise the bare name "policy-engine" is looked up on $PATH. An
// unresolvable binary is a hard configuration error (fail-loud, mirroring
// resolveAuditBin). Only called when config.PolicyBin is non-empty.
func resolvePolicyBin(configured string) (string, error) {
	if configured != "" {
		resolved, err := exec.LookPath(configured)
		if err != nil {
			return "", fmt.Errorf("run config: %s %q is not an executable policy-engine binary: %w", EnvPolicyBin, configured, err)
		}
		return resolved, nil
	}
	resolved, err := exec.LookPath("policy-engine")
	if err != nil {
		return "", fmt.Errorf("run config: %s is set but no policy-engine binary resolves (set %s or add policy-engine to PATH): %w", EnvPolicyBin, EnvPolicyBin, err)
	}
	return resolved, nil
}

// newAuditSink is the seam runtime.Run uses to construct the audit Sink when
// AGENT_BUILDER_AUDIT_RECORD is set. The production implementation is
// newBlockSink (the os/exec-backed audit-trail block sink). Tests override it to
// inject a FakeSink and assert exactly which audit events the run emits — in
// particular, that the no-eligible-executor path (task 095) emits none.
var newAuditSink = newBlockSink

// newBlockSink resolves the audit-trail binary and verifies the chain logfile
// path is writable, then constructs the production audit.BlockSink. It fails
// fast with a clear configuration error when the binary cannot be resolved or
// the path cannot be written — auditing is never silently skipped once
// AGENT_BUILDER_AUDIT_RECORD is configured. The supervisor depends only on the
// audit.Sink interface; BlockSink reaches the block over os/exec, so no block
// package enters the supervisor import graph (F-003 holds).
func newBlockSink(config Config) (audit.Sink, error) {
	binPath, err := resolveAuditBin(config.AuditBin)
	if err != nil {
		return nil, err
	}
	if err := requireWritable(config.AuditRecordPath); err != nil {
		return nil, err
	}
	return audit.NewBlockSink(binPath, config.AuditRecordPath), nil
}

// newCheckpointSigner constructs an audit.CheckpointSigner when the checkpoint
// signing key env var is set. It fails fast (before dispatch, same as
// newBlockSink) when:
//   - The signing key file does not exist.
//   - The audit-trail binary cannot be resolved.
//   - The output directory is not writable (when AuditCheckpointOut is set).
//
// When AuditCheckpointKey is empty (checkpoint disabled), returns nil, nil.
func newCheckpointSigner(config Config) (*audit.CheckpointSigner, error) {
	if config.AuditCheckpointKey == "" {
		return nil, nil // checkpoint disabled; opt-in
	}
	if err := resolveCheckpointConfig(config); err != nil {
		return nil, err
	}
	binPath, err := resolveAuditBin(config.AuditBin)
	if err != nil {
		return nil, err
	}
	return audit.NewCheckpointSigner(
		binPath,
		config.AuditRecordPath,
		config.AuditCheckpointLogID,
		config.AuditCheckpointKey,
		config.AuditCheckpointOut,
	), nil
}

// resolveCheckpointConfig validates the checkpoint-specific configuration
// fields before dispatch, mirroring the resolveAuditBin/requireWritable pattern.
// It is only called when AuditCheckpointKey is non-empty (checkpoint enabled).
func resolveCheckpointConfig(config Config) error {
	// The signing key file must exist.
	if _, err := os.Stat(config.AuditCheckpointKey); err != nil {
		return fmt.Errorf("run config: %s %q is not accessible: %w", EnvAuditCheckpointKey, config.AuditCheckpointKey, err)
	}
	// When an output path is specified, the parent directory must be writable.
	if config.AuditCheckpointOut != "" {
		if err := requireWritableDir(EnvAuditCheckpointOut, filepath.Dir(config.AuditCheckpointOut)); err != nil {
			return err
		}
	}
	return nil
}

// requireWritableDir confirms the directory at path exists and is writable
// before dispatch. It is used by resolveCheckpointConfig to validate the
// output directory for the checkpoint JSON.
func requireWritableDir(envName, dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("run config: %s parent directory %q is not accessible: %w", envName, dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("run config: %s parent directory %q is not a directory", envName, dir)
	}
	// Probe writability by creating a temp file in the directory.
	f, err := os.CreateTemp(dir, ".agent-builder-probe-*")
	if err != nil {
		return fmt.Errorf("run config: %s parent directory %q is not writable: %w", envName, dir, err)
	}
	_ = f.Close()
	_ = os.Remove(f.Name())
	return nil
}

// resolveAuditBin resolves the audit-trail binary path: an explicit
// AGENT_BUILDER_AUDIT_BIN value (validated executable) takes precedence,
// otherwise the bare name "audit-trail" is looked up on $PATH. An unresolvable
// binary is a hard configuration error.
func resolveAuditBin(configured string) (string, error) {
	if configured != "" {
		resolved, err := exec.LookPath(configured)
		if err != nil {
			return "", fmt.Errorf("run config: %s %q is not an executable audit-trail binary: %w", EnvAuditBin, configured, err)
		}
		return resolved, nil
	}
	resolved, err := exec.LookPath("audit-trail")
	if err != nil {
		return "", fmt.Errorf("run config: %s is set but no audit-trail binary resolves (set %s or add audit-trail to PATH): %w", EnvAuditRecord, EnvAuditBin, err)
	}
	return resolved, nil
}

// requireWritable confirms the audit chain logfile path can be created/appended
// before dispatch. The block owns the chain format and appends to this path; we
// only verify the host side can write it so a misconfigured path fails loudly
// up front rather than mid-run.
func requireWritable(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // operator-supplied audit chain path
	if err != nil {
		return fmt.Errorf("run config: %s %q is not writable: %w", EnvAuditRecord, path, err)
	}
	// O_CREATE's mode argument only applies to a file this call creates; a
	// pre-existing file (e.g. from a prior deployment running before this fix,
	// which opened with 0o644) keeps its on-disk permissions untouched by
	// O_CREATE|O_APPEND. Chmod unconditionally so both fresh and upgraded
	// deployments end up at 0o600 (task 163).
	if err := os.Chmod(path, 0o600); err != nil {
		_ = file.Close()
		return fmt.Errorf("run config: %s %q permissions could not be tightened to 0600: %w", EnvAuditRecord, path, err)
	}
	return file.Close()
}

func validatePaths(config Config) error {
	isCompleter := isCompleterRecipe(config.RecipeName)
	if !isCompleter {
		if strings.TrimSpace(config.Worktree) == "" {
			if config.DispatchedTask == nil || strings.TrimSpace(config.TaskRoot) == "" {
				return fmt.Errorf("run config: missing %s (and %s) for recipe %q", EnvWorktree, EnvTaskRoot, config.RecipeName)
			}
			return missingConfig(EnvWorktree)
		}
		if config.DispatchedTask == nil && strings.TrimSpace(config.TaskRoot) == "" {
			return missingConfig(EnvTaskRoot)
		}
		if config.RecipeName == "coding-agent" && strings.TrimSpace(config.PublishRemote) == "" {
			return missingConfig(EnvPublishRemote)
		}
	}
	if (!isCompleter && config.DispatchedTask == nil) || strings.TrimSpace(config.TaskRoot) != "" {
		if err := requireDir(EnvTaskRoot, config.TaskRoot); err != nil {
			return err
		}
	}
	if err := requireDir(EnvWorktree, config.Worktree); err != nil {
		return err
	}
	return nil
}

func requireDir(name, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("run config: %s %q is not usable: %w", name, path, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("run config: %s %q is not a directory", name, path)
	}
	return nil
}

func missingConfig(name string) error {
	return fmt.Errorf("run config: missing %s", name)
}

func cleanPath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

// getenvSecretSource wraps a getenv function as a secrets.SecretSource.
// This lets ConfigFromEnv delegate token reads through the SecretSource seam
// while preserving the existing getenv-based test contract (tests pass a fake
// getenv; the SecretSource reads from the same fake getenv, so results match).
func getenvSecretSource(getenv func(string) string) secrets.SecretSource {
	return &envFuncSecretSource{getenv: getenv}
}

// envFuncSecretSource implements secrets.SecretSource backed by an arbitrary
// getenv function rather than os.Getenv. Used internally by ConfigFromEnv.
type envFuncSecretSource struct {
	getenv func(string) string
}

func (s *envFuncSecretSource) ProviderToken() (authToken, oauthToken string) {
	return s.getenv(executor.ClaudeCLIAuthEnv), s.getenv(executor.ClaudeCLIOAuthEnv)
}

func (s *envFuncSecretSource) PublisherTokens() (gitToken, githubToken string) {
	return s.getenv(EnvGitToken), s.getenv(EnvGitHubToken)
}

func (s *envFuncSecretSource) NamedProviderToken(ref string) (string, error) {
	if strings.TrimSpace(ref) == "" {
		return "", secrets.ErrSecretNotFound
	}
	envVarName := secrets.EnvSecretPrefix + strings.ToUpper(strings.ReplaceAll(ref, "-", "_"))
	token := strings.TrimSpace(s.getenv(envVarName))
	if token == "" {
		return "", secrets.ErrSecretNotFound
	}
	return token, nil
}

type sandboxBox struct {
	runner    sandbox.Runner
	worktree  string
	launcher  string
	backend   string
	wiring    sandbox.RunWiring
	tier      string // exec-sandbox tier; "" => backend default (set by policy tier_select)
	limits    sandbox.Limits
	skipProbe bool
}

func (b sandboxBox) Create(task supervisor.Task) (supervisor.BoxHandle, error) {
	if b.skipProbe {
		return supervisor.BoxHandle{
			ID:       "sandbox-" + strings.TrimSpace(task.ID),
			Worktree: b.worktree,
			Backend:  "completer",
		}, nil
	}
	if b.runner == nil {
		return supervisor.BoxHandle{}, fmt.Errorf("run config: missing sandbox runner")
	}
	// The execution-box image is ENTRYPOINT ["/bin/sh"] (ADR 032), so the command
	// is passed to /bin/sh as its arguments: a bare ["/bin/true"] becomes `sh /bin/true`,
	// which makes the shell read the ELF binary as a script ("ELF: not found", exit 2).
	// Use an sh -c form so the box-liveness probe runs `sh -c true` and exits 0.
	_, exitCode, err := b.runner.Run(sandbox.Request{
		Command:  []string{"-c", "true"},
		Worktree: b.worktree,
		Limits:   b.limits,
		Tier:     b.tier,
		Wiring:   b.wiring,
	})
	if err != nil {
		return supervisor.BoxHandle{}, err
	}
	if exitCode != 0 {
		return supervisor.BoxHandle{}, fmt.Errorf("sandbox: create probe exited %d", exitCode)
	}
	return supervisor.BoxHandle{
		ID:       "sandbox-" + strings.TrimSpace(task.ID),
		Worktree: b.worktree,
		Backend:  b.backend,
	}, nil
}

// Kill is an intentional no-op. In the current architecture the CLI-shaped
// executors invoke their subprocess directly via exec.CommandContext — there is no
// persistent, separately-killable box-level process for this hook to terminate.
// Real in-flight termination on a cancel or wall-clock timeout is achieved by the
// supervisor cancelling the run-scoped context threaded through Executor.Run
// (tasks 155-156), which the exec.CommandContext-based executors observe to kill
// their subprocess — NOT by a box-level kill here. This returns nil so the
// supervisor's kill/teardown ordering (task 116) stays intact; when a genuinely
// separately-killable containment box exists, this is where its kill goes.
func (b sandboxBox) Kill(supervisor.BoxHandle) error {
	return nil
}

// Teardown is an intentional no-op, for the same reason as Kill: no persistent
// box-level resource is held open across the run that needs explicit teardown here
// (the ephemeral worktree/box lifecycle is managed elsewhere). It returns nil so
// the supervisor's teardown defer completes cleanly; when a real box resource is
// introduced, its teardown goes here.
func (b sandboxBox) Teardown(supervisor.BoxHandle) error {
	return nil
}

type retryingInBoxLoop struct {
	executor       supervisor.Executor
	gate           supervisor.Gate
	worktree       string
	launcher       string
	statusWriter   agentloop.StatusWriter
	policy         agentloop.RetryPolicy
	publisher      branchpub.Publisher
	publishRemote  string
	publishSecrets []string
}

func (l retryingInBoxLoop) RunInside(ctx context.Context, handle supervisor.BoxHandle, task supervisor.Task, streams supervisor.RunStreams) error {
	runID := auditRunID(task, handle)
	writeCommand(streams, "containment=%s launcher=%s", handle.Backend, l.launcher)
	emitAudit(streams, audit.AuditEvent{
		Action: audit.ActionContainment, RunID: runID, TaskID: task.ID,
		Detail: audit.EventDetail{Launcher: l.launcher},
	})
	writeCommand(streams, "pick task %s", task.ID)
	emitAudit(streams, audit.AuditEvent{Action: audit.ActionPick, RunID: runID, TaskID: task.ID})
	writeStdout(streams, "task %s selected\n", task.ID)

	runner, err := agentloop.NewRetryingLoop(singleTaskSource{task: task}, l.executor, l.gate, l.worktree, l.statusWriter, l.policy)
	if err != nil {
		return err
	}
	outcome, err := runner.RunOnce(ctx)
	if err != nil {
		return err
	}
	for _, state := range outcome.LastOutcome.Trace {
		switch state {
		case agentloop.StateAttempt:
			writeCommand(streams, "attempt task %s attempt=%d", task.ID, outcome.Attempts)
			emitAudit(streams, audit.AuditEvent{
				Action: audit.ActionAttempt, RunID: runID, TaskID: task.ID,
				Detail: audit.EventDetail{Attempt: outcome.Attempts},
			})
		case agentloop.StateVerify:
			writeCommand(streams, "verify worktree %s", l.worktree)
			emitAudit(streams, audit.AuditEvent{
				Action: audit.ActionVerify, RunID: runID, TaskID: task.ID,
				Verdict: auditVerdict(outcome.LastOutcome.Verdict),
			})
		}
	}

	switch outcome.Kind {
	case agentloop.RetryOutcomeDone:
		writeStdout(streams, "executor attempt completed: branch=%s\n", outcome.Branch)
		writeStdout(streams, "gate passed: %s\n", summarizeVerdict(outcome.LastOutcome.Verdict))
		writeCommand(streams, "publish branch %s remote=%s", outcome.Branch, l.redact(l.publishRemote))
		emitAudit(streams, audit.AuditEvent{
			Action: audit.ActionPublish, RunID: runID, TaskID: task.ID,
			Detail: audit.EventDetail{Branch: outcome.Branch, Remote: l.redact(l.publishRemote)},
		})
		if l.publisher == nil {
			return fmt.Errorf("run: publish task %s: missing publisher", task.ID)
		}
		result, err := l.publisher.Publish(ctx, branchpub.Request{
			Task:     task,
			Worktree: l.worktree,
			Branch:   outcome.Branch,
			Remote:   l.publishRemote,
		})
		if err != nil {
			message := l.redact(err.Error())
			writeStderr(streams, "publication failed: %s\n", message)
			return fmt.Errorf("run: publish task %s: %s", task.ID, message)
		}
		prArtifact := result.PRURL
		if prArtifact == "" {
			prArtifact = result.PRID
		}
		writeStdout(streams, "publication recorded: branch=%s pr=%s\n", outcome.Branch, l.redact(prArtifact))
		writeCommand(streams, "finish task %s outcome=completed branch=%s pr=%s", task.ID, outcome.Branch, l.redact(prArtifact))
		emitAudit(streams, audit.AuditEvent{
			Action: audit.ActionFinish, RunID: runID, TaskID: task.ID, Outcome: audit.OutcomeCompleted,
			Detail: audit.EventDetail{Branch: outcome.Branch},
		})
		return nil
	case agentloop.RetryOutcomeEscalated:
		writeFailureEvidence(streams, outcome.LastOutcome)
		writeStderr(streams, "task %s escalated after %d attempts\n", task.ID, outcome.Attempts)
		emitAudit(streams, audit.AuditEvent{
			Action: audit.ActionEscalate, RunID: runID, TaskID: task.ID,
			Detail: audit.EventDetail{Attempt: outcome.Attempts},
		})
		emitAudit(streams, audit.AuditEvent{
			Action: audit.ActionFinish, RunID: runID, TaskID: task.ID, Outcome: audit.OutcomeFailed,
		})
		return fmt.Errorf("run: task %s escalated after %d attempts", task.ID, outcome.Attempts)
	case agentloop.RetryOutcomeIdle:
		writeStdout(streams, "no ready task\n")
		return nil
	default:
		return fmt.Errorf("run: unexpected retry outcome %q", outcome.Kind)
	}
}

func (l retryingInBoxLoop) redact(text string) string {
	return branchpub.Redact(text, l.publishSecrets)
}

type singleTaskSource struct {
	task supervisor.Task
}

func (s singleTaskSource) Next() (supervisor.Task, bool, error) {
	return s.task, true, nil
}

type noopStatusWriter struct{}

func (noopStatusWriter) WriteStatus(string, tasksource.WritableStatus) (tasksource.StatusWriteResult, error) {
	return tasksource.StatusWriteResult{}, nil
}

func summarizeVerdict(verdict gate.Verdict) string {
	if len(verdict.Results) == 0 {
		if verdict.OK {
			return "no steps"
		}
		return "failed before steps"
	}
	parts := make([]string, 0, len(verdict.Results))
	for _, result := range verdict.Results {
		status := "FAIL"
		if result.OK {
			status = "PASS"
		}
		parts = append(parts, status+" "+result.Name)
	}
	return strings.Join(parts, "; ")
}

func writeFailureEvidence(streams supervisor.RunStreams, outcome agentloop.Outcome) {
	switch outcome.Failure.Reason {
	case agentloop.FailureExecutorError:
		if outcome.Failure.Err != nil {
			writeStderr(streams, "executor error: %v\n", outcome.Failure.Err)
		}
	case agentloop.FailureExecutorIncomplete:
		writeStderr(streams, "executor incomplete: branch=%s\n", outcome.Branch)
	case agentloop.FailureGate:
		writeStderr(streams, "gate failed: %s\n", summarizeVerdict(outcome.Verdict))
		for _, result := range outcome.Verdict.Results {
			if result.OK {
				continue
			}
			output := strings.TrimSpace(result.Output)
			if output == "" {
				output = "no output"
			}
			writeStderr(streams, "gate step %s failed: %s\n", result.Name, output)
			return
		}
	}
}

func writeCommand(streams supervisor.RunStreams, format string, args ...any) {
	if streams.Command == nil {
		return
	}
	_, _ = fmt.Fprintf(streams.Command, format, args...)
}

// maybeEmitPolicyDecision emits an ActionPolicyDecision audit event when either
// the audit_emit obligation is present (outcome.auditEmit == true) OR the Decide
// call itself failed and fail-closed to deny (outcome.transportFailure == true).
// The transport-failure case forces emission regardless of the normal audit_emit
// gate, because no obligation can exist in a response that never arrived (task
// 166); it also sets Detail.Reason to the classification string so the fail-closed
// deny is distinguishable in the audit chain from an obligation-driven emission
// (which leaves Detail.Reason empty, unchanged from task 073). A nil sink is a
// no-op in both cases. Append errors are intentionally swallowed: the event is a
// side-effect and does not affect routing (same convention as emitAudit).
func maybeEmitPolicyDecision(sink audit.Sink, taskID string, outcome gateOutcome) {
	if !outcome.auditEmit && !outcome.transportFailure {
		return
	}
	if sink == nil {
		return
	}
	detail := audit.EventDetail{
		PolicyDecision: outcome.policyDecision,
		PolicyReason:   outcome.policyReason,
	}
	if outcome.transportFailure {
		detail.Reason = outcome.classifyReason
	}
	_ = sink.Append(audit.AuditEvent{
		Action: audit.ActionPolicyDecision,
		RunID:  taskID,
		TaskID: taskID,
		Detail: detail,
	})
}

// emitAudit projects one typed action event through the optional audit Sink. It
// is a no-op when no Sink is configured (streams.Audit == nil), so a run without
// AGENT_BUILDER_AUDIT_RECORD behaves exactly as before. Only typed action events
// flow here — raw stdout/stderr stay in the RunRecord and never reach the Sink.
//
// Append errors are intentionally swallowed for the in-loop projection: the
// chain is a parallel durable artifact, not the run's control flow, and the
// block-severity integrity gate (VerifyChain) is what surfaces a corrupt chain.
// Misconfiguration (unresolvable binary / unwritable path) is caught up front by
// newBlockSink before dispatch, so a live Append failure here is a block-side
// fault, not a silent skip of a configured audit.
func emitAudit(streams supervisor.RunStreams, ev audit.AuditEvent) {
	if streams.Audit == nil {
		return
	}
	_ = streams.Audit.Append(ev)
}

// auditRunID derives the run correlation id used in audit events, matching the
// RunRecord's run-id shape ("<task>/<box>").
func auditRunID(task supervisor.Task, handle supervisor.BoxHandle) string {
	parts := make([]string, 0, 2)
	if id := strings.TrimSpace(task.ID); id != "" {
		parts = append(parts, id)
	}
	if id := strings.TrimSpace(handle.ID); id != "" {
		parts = append(parts, id)
	}
	if len(parts) == 0 {
		return "run"
	}
	return strings.Join(parts, "/")
}

// auditVerdict maps a gate verdict onto the typed audit verdict.
func auditVerdict(verdict gate.Verdict) audit.AuditVerdict {
	if verdict.OK {
		return audit.VerdictPass
	}
	return audit.VerdictFail
}

func writeStdout(streams supervisor.RunStreams, format string, args ...any) {
	if streams.Stdout == nil {
		return
	}
	_, _ = fmt.Fprintf(streams.Stdout, format, args...)
}

func writeStderr(streams supervisor.RunStreams, format string, args ...any) {
	if streams.Stderr == nil {
		return
	}
	_, _ = fmt.Fprintf(streams.Stderr, format, args...)
}

func newProductionGate() (supervisor.Gate, error) {
	verifier, err := gate.New(
		gate.CodeScannerStep{},
		gate.DepScanStep{},
		gate.GoFmtStep{},
		gate.GoBuildStep{},
		gate.GoVetStep{},
		gate.GoTestStep{},
		gate.GolangciLintStep{},
	)
	if err != nil {
		return nil, fmt.Errorf("construct production gate: %w", err)
	}
	return verifier, nil
}
