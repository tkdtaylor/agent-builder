package registry

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// TranslationProxySeam names the local-entry endpoint convention.
//
// A local entry uses HarnessClaudeCLI with its Endpoint pointing at a
// translation proxy rather than the Anthropic cloud API. The translation proxy
// presents an Anthropic-compatible endpoint over an OpenAI-API local inference
// server (the LiteLLM / claude-code-router pattern). The Claude Code CLI
// honors ANTHROPIC_BASE_URL, so redirecting it to the proxy drives a local
// model without introducing a new harness. Local entries carry no cloud auth
// (SecretRef == "", Budget.Limit == 0: unlimited).
//
// Typical setup:
//
//	Ollama (local model) -> LiteLLM or claude-code-router (translation proxy) -> Claude CLI (ANTHROPIC_BASE_URL)
const TranslationProxySeam = "litellm/claude-code-router"

const (
	registryEnvPrefix     = "AGENT_BUILDER_REGISTRY_"
	registryEnabledSuffix = "_ENABLED"
)

// knownEntries maps well-known entry IDs to their default harness drivers when
// AGENT_BUILDER_REGISTRY_<ID>_HARNESS is omitted.
var knownEntries = map[string]HarnessDriver{
	"claude-oauth":     HarnessClaudeCLI,
	"claude-haiku":     HarnessClaudeCLI,
	"claude-sonnet":    HarnessClaudeCLI,
	"claude-opus":      HarnessClaudeCLI,
	"local-qwen":       HarnessClaudeCLI,
	"local":            HarnessClaudeCLI,
	"local-ollama":     HarnessOllamaNative,
	"codex":            HarnessCodexCLI,
	"gemini":           HarnessGeminiCLI,
	"antigravity":      HarnessAntigravityCLI,
	"agy-gemini-flash": HarnessAntigravityCLI,
	"agy-gemini-pro":   HarnessAntigravityCLI,
}

// localHarnessEntries lists well-known entry IDs that can have empty SecretRef
// (local translation proxy or subscription/OAuth keyring authentication).
var localHarnessEntries = map[string]struct{}{
	"local-qwen":       {},
	"local":            {},
	"local-ollama":     {},
	"gemini":           {},
	"antigravity":      {},
	"agy-gemini-flash": {},
	"agy-gemini-pro":   {},
}

// LoadFromEnv scans the process environment for AGENT_BUILDER_REGISTRY_<ID>_ENABLED
// entries (both custom and well-known) and returns enabled entries in deterministic
// lexicographical ID order, or an error if required fields are missing or malformed.
func LoadFromEnv() ([]RegistryEntry, error) {
	return LoadFromEnviron(os.Environ())
}

// LoadFromEnviron parses registry entries from an explicit KEY=VALUE environment
// slice in deterministic sorted ID order.
func LoadFromEnviron(environ []string) ([]RegistryEntry, error) {
	envMap := make(map[string]string, len(environ))
	for _, kv := range environ {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		envMap[key] = val
	}
	return loadFromCandidatesAndGetenv(environ, func(key string) string {
		return envMap[key]
	})
}

// LoadFromGetenv loads registry entries using an injected getenv lookup function,
// discovering candidate entry IDs from both well-known defaults and any
// AGENT_BUILDER_REGISTRY_<ID>_ENABLED keys present in the process environment
// while reading all values exclusively through getenv.
func LoadFromGetenv(getenv func(string) string) ([]RegistryEntry, error) {
	if getenv == nil {
		return LoadFromEnv()
	}
	return loadFromCandidatesAndGetenv(os.Environ(), getenv)
}

func loadFromCandidatesAndGetenv(environ []string, getenv func(string) string) ([]RegistryEntry, error) {
	idToSafePrefix := make(map[string]string, len(knownEntries))
	for id := range knownEntries {
		idToSafePrefix[id] = envSafeID(id)
	}

	for _, kv := range environ {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			key = kv
		}
		if !strings.HasPrefix(key, registryEnvPrefix) || !strings.HasSuffix(key, registryEnabledSuffix) {
			continue
		}
		rawID := strings.TrimSuffix(strings.TrimPrefix(key, registryEnvPrefix), registryEnabledSuffix)
		if strings.Trim(rawID, "_-") == "" {
			continue
		}
		normID := normalizeEntryID(rawID)
		if _, exists := idToSafePrefix[normID]; !exists {
			idToSafePrefix[normID] = rawID
		}
	}

	sortedIDs := make([]string, 0, len(idToSafePrefix))
	for id := range idToSafePrefix {
		sortedIDs = append(sortedIDs, id)
	}
	sort.Strings(sortedIDs)

	var entries []RegistryEntry
	for _, entryID := range sortedIDs {
		safeID := idToSafePrefix[entryID]
		canonicalSafeID := envSafeID(entryID)

		enabledKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_ENABLED", canonicalSafeID)
		enabledRaw := getenv(enabledKey)
		if enabledRaw == "" && safeID != canonicalSafeID {
			enabledKey = fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_ENABLED", safeID)
			enabledRaw = getenv(enabledKey)
		} else {
			safeID = canonicalSafeID
		}

		enabled, err := parseEnabledBool(entryID, enabledKey, enabledRaw)
		if err != nil {
			return nil, err
		}
		if !enabled {
			continue
		}

		harnessKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_HARNESS", safeID)
		harnessRaw := strings.TrimSpace(getenv(harnessKey))
		var harness HarnessDriver
		if harnessRaw != "" {
			parsedHarness, ok := parseHarnessDriver(harnessRaw)
			if !ok {
				return nil, fmt.Errorf("invalid %s for entry %q: unknown harness driver %q", harnessKey, entryID, harnessRaw)
			}
			harness = parsedHarness
		} else if defaultHarness, ok := knownEntries[entryID]; ok {
			harness = defaultHarness
		} else {
			return nil, fmt.Errorf("missing required field HARNESS (%s) for enabled entry %q", harnessKey, entryID)
		}

		entry := RegistryEntry{
			ID:      entryID,
			Harness: harness,
		}

		endpointKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_ENDPOINT", safeID)
		endpoint := strings.TrimSpace(getenv(endpointKey))
		if endpoint == "" {
			return nil, fmt.Errorf("missing required field ENDPOINT for enabled entry %q", entryID)
		}
		entry.Endpoint = endpoint

		secretRefKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_SECRET_REF", safeID)
		secretRef := strings.TrimSpace(getenv(secretRefKey))
		if secretRef == "" && !isSecretRefOptional(entryID, harness, endpoint) {
			return nil, fmt.Errorf("missing required field SECRET_REF for enabled entry %q", entryID)
		}
		entry.SecretRef = secretRef

		modelKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_MODEL", safeID)
		model := strings.TrimSpace(getenv(modelKey))
		if model == "" {
			return nil, fmt.Errorf("missing required field MODEL for enabled entry %q", entryID)
		}
		entry.ModelID = model

		tierKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_CAPABILITY_TIER", safeID)
		tierStr := strings.TrimSpace(getenv(tierKey))
		if tierStr == "" {
			return nil, fmt.Errorf("missing required field CAPABILITY_TIER for enabled entry %q", entryID)
		}
		tier, err := strconv.Atoi(tierStr)
		if err != nil {
			return nil, fmt.Errorf("invalid CAPABILITY_TIER for entry %q: %q is not an integer", entryID, tierStr)
		}
		if tier < 0 {
			return nil, fmt.Errorf("invalid %s for entry %q: %d must be non-negative", tierKey, entryID, tier)
		}
		entry.CapabilityTier = tier

		costKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_COST_WEIGHT", safeID)
		costStr := strings.TrimSpace(getenv(costKey))
		if costStr == "" {
			return nil, fmt.Errorf("missing required field COST_WEIGHT for enabled entry %q", entryID)
		}
		cost, err := strconv.Atoi(costStr)
		if err != nil {
			return nil, fmt.Errorf("invalid COST_WEIGHT for entry %q: %q is not an integer", entryID, costStr)
		}
		if cost < 0 {
			return nil, fmt.Errorf("invalid %s for entry %q: %d must be non-negative", costKey, entryID, cost)
		}
		entry.CostWeight = cost

		budgetLimitKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_BUDGET_LIMIT", safeID)
		budgetLimitStr := strings.TrimSpace(getenv(budgetLimitKey))
		if budgetLimitStr != "" {
			limit, err := strconv.Atoi(budgetLimitStr)
			if err != nil {
				return nil, fmt.Errorf("invalid BUDGET_LIMIT for entry %q: %q is not an integer", entryID, budgetLimitStr)
			}
			if limit < 0 {
				return nil, fmt.Errorf("invalid %s for entry %q: %d must be non-negative", budgetLimitKey, entryID, limit)
			}
			entry.Budget.Limit = limit
		}

		budgetWindowKey := fmt.Sprintf("AGENT_BUILDER_REGISTRY_%s_BUDGET_WINDOW", safeID)
		budgetWindowStr := strings.TrimSpace(getenv(budgetWindowKey))
		if budgetWindowStr != "" {
			window, err := time.ParseDuration(budgetWindowStr)
			if err != nil {
				return nil, fmt.Errorf("invalid BUDGET_WINDOW for entry %q: %q is not a valid duration", entryID, budgetWindowStr)
			}
			if window < 0 {
				return nil, fmt.Errorf("invalid %s for entry %q: %q must be non-negative", budgetWindowKey, entryID, budgetWindowStr)
			}
			entry.Budget.Window = window
		}

		if entry.Budget.Limit > 0 && entry.Budget.Window <= 0 {
			return nil, fmt.Errorf("invalid %s for entry %q: positive %s (%d) requires %s > 0", budgetWindowKey, entryID, budgetLimitKey, entry.Budget.Limit, budgetWindowKey)
		}

		entry.Availability = Availability{
			Status:  AvailStatusAvailable,
			ResetAt: time.Time{},
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

func parseEnabledBool(entryID, enabledKey, raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s for entry %q: %q is not a valid boolean", enabledKey, entryID, raw)
	}
}

func parseHarnessDriver(raw string) (HarnessDriver, bool) {
	switch HarnessDriver(strings.TrimSpace(raw)) {
	case HarnessClaudeCLI:
		return HarnessClaudeCLI, true
	case HarnessCodexCLI:
		return HarnessCodexCLI, true
	case HarnessGeminiCLI:
		return HarnessGeminiCLI, true
	case HarnessAntigravityCLI:
		return HarnessAntigravityCLI, true
	case HarnessOllamaNative:
		return HarnessOllamaNative, true
	default:
		return "", false
	}
}

func isSecretRefOptional(entryID string, harness HarnessDriver, endpoint string) bool {
	if _, ok := localHarnessEntries[entryID]; ok {
		return true
	}
	switch harness {
	case HarnessOllamaNative, HarnessAntigravityCLI, HarnessGeminiCLI:
		return true
	case HarnessClaudeCLI:
		return isLocalEndpoint(endpoint)
	default:
		return false
	}
}

func isLocalEndpoint(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func normalizeEntryID(rawID string) string {
	return strings.ToLower(strings.ReplaceAll(rawID, "_", "-"))
}

// envSafeID converts an entry ID to a safe env var suffix (e.g., "claude-oauth" -> "CLAUDE_OAUTH").
func envSafeID(id string) string {
	return strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
}
