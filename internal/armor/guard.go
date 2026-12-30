// Package armor adapts an external armor process/service to the ingestion guard seam.
package armor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tkdtaylor/agent-builder/internal/ingestion"
)

var (
	ErrMissingCommand     = errors.New("armor: missing command")
	ErrMalformedOutput    = errors.New("armor: malformed output")
	ErrArmorProcessFailed = errors.New("armor: process failed")
)

// Runner is the external invocation seam used by Guard.
type Runner interface {
	Run(context.Context, Request) (Response, error)
}

// Request is the JSON-compatible payload sent to the external armor process.
type Request struct {
	CandidateID string            `json:"candidate_id"`
	Kind        string            `json:"kind"`
	Content     string            `json:"content,omitempty"`
	SourceURI   string            `json:"source_uri,omitempty"`
	MediaType   string            `json:"media_type,omitempty"`
	ToolName    string            `json:"tool_name,omitempty"`
	Arguments   json.RawMessage   `json:"arguments,omitempty"`
	TargetURI   string            `json:"target_uri,omitempty"`
	Provenance  map[string]string `json:"provenance,omitempty"`
}

// Response is the external armor result shape consumed by the adapter.
type Response struct {
	Decision string            `json:"decision,omitempty"`
	Reason   string            `json:"reason,omitempty"`
	Findings []Finding         `json:"findings,omitempty"`
	Warnings []string          `json:"warnings,omitempty"`
	Metadata map[string]string `json:"metadata,omitempty"`

	// Real armor CLI and daemon fields.
	Verdict  string `json:"verdict,omitempty"`
	SignalID string `json:"signal_id,omitempty"`
	Message  string `json:"message,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

// Finding is one armor finding.
type Finding struct {
	Category string `json:"category,omitempty"`
	Severity string `json:"severity,omitempty"`
	Message  string `json:"message,omitempty"`
	RuleID   string `json:"rule_id,omitempty"`
	Summary  string `json:"summary,omitempty"`
}

// ProcessRunner invokes an external armor-compatible command over JSON stdin/stdout.
type ProcessRunner struct {
	Command        []string
	SubcommandMode bool
}

// Run sends the request JSON to the configured command and parses JSON output.
func (r ProcessRunner) Run(ctx context.Context, request Request) (Response, error) {
	if len(r.Command) == 0 || strings.TrimSpace(r.Command[0]) == "" {
		return Response{}, ErrMissingCommand
	}

	var args []string
	var stdinBytes []byte

	isRealCLI := r.SubcommandMode || (len(r.Command) == 1 && filepath.Base(r.Command[0]) == "armor")
	if isRealCLI {
		if request.Kind == string(ingestion.CandidateKindToolCall) || request.ToolName != "" {
			args = append(args, "check", "tool")
			if request.ToolName != "" {
				args = append(args, "--tool-name", request.ToolName)
			}
			args = append(args, "--json")
			if len(request.Arguments) > 0 {
				stdinBytes = request.Arguments
			} else {
				stdinBytes = []byte("{}")
			}
		} else if strings.TrimSpace(request.SourceURI) != "" {
			args = append(args, "check", "fetched", "--url", request.SourceURI, "--json")
			stdinBytes = []byte(request.Content)
		} else {
			args = append(args, "check", "input", "--json")
			stdinBytes = []byte(request.Content)
		}
	} else {
		payload, err := json.Marshal(request)
		if err != nil {
			return Response{}, fmt.Errorf("armor: marshal request: %w", err)
		}
		stdinBytes = payload
	}

	cmd := exec.CommandContext(ctx, r.Command[0], append(r.Command[1:], args...)...)
	cmd.Stdin = bytes.NewReader(stdinBytes)

	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 100 && len(bytes.TrimSpace(stdout.Bytes())) > 0 {
			// Real armor CLI exits with code 100 on block verdict.
			// Valid JSON output is processed below.
		} else {
			detail := strings.TrimSpace(stderr.String())
			if detail == "" {
				detail = strings.TrimSpace(stdout.String())
			}
			if detail == "" {
				detail = runErr.Error()
			}
			return Response{}, fmt.Errorf("armor: invocation failed: %w: %s", runErr, detail)
		}
	}

	return ParseResponse(stdout.Bytes())
}

// ParseResponse parses raw JSON output from an armor process, supporting both the
// legacy {"decision":"..."} adapter shape and the real armor CLI {"verdict":"..."} shape.
func ParseResponse(data []byte) (Response, error) {
	return parseResponse(data)
}

func parseResponse(data []byte) (Response, error) {
	var resp Response
	if err := json.Unmarshal(data, &resp); err != nil {
		return Response{}, fmt.Errorf("%w: %v", ErrMalformedOutput, err)
	}

	if strings.TrimSpace(resp.Decision) == "" && strings.TrimSpace(resp.Verdict) != "" {
		switch strings.ToLower(strings.TrimSpace(resp.Verdict)) {
		case "pass", "advisory":
			resp.Decision = string(ingestion.DecisionAllow)
			if strings.TrimSpace(resp.Reason) == "" {
				resp.Reason = strings.TrimSpace(resp.Message)
			}
		case "block":
			resp.Decision = string(ingestion.DecisionBlock)
			reason := strings.TrimSpace(resp.Message)
			if reason == "" {
				reason = strings.TrimSpace(resp.SignalID)
			}
			resp.Reason = reason
			if len(resp.Findings) == 0 && (resp.SignalID != "" || resp.Message != "") {
				resp.Findings = []Finding{
					{
						RuleID:   strings.TrimSpace(resp.SignalID),
						Summary:  strings.TrimSpace(resp.Message),
						Category: strings.TrimSpace(resp.SignalID),
						Message:  strings.TrimSpace(resp.Message),
					},
				}
			}
		case "error":
			detail := strings.TrimSpace(resp.Message)
			if detail == "" {
				detail = "error verdict"
			}
			return Response{}, fmt.Errorf("%w: %s", ErrArmorProcessFailed, detail)
		default:
			return Response{}, fmt.Errorf("%w: unrecognized verdict %q", ErrArmorProcessFailed, resp.Verdict)
		}
	}

	return resp, nil
}

// Config configures an armor Guard.
type Config struct {
	Runner         Runner
	Command        []string
	SubcommandMode bool
	Timeout        time.Duration
}

// Guard adapts external armor results to ingestion.Decision.
type Guard struct {
	runner  Runner
	timeout time.Duration
}

// NewGuard constructs a Guard. If Runner is nil, Command configures a ProcessRunner.
func NewGuard(config Config) Guard {
	runner := config.Runner
	if runner == nil {
		runner = ProcessRunner{
			Command:        append([]string(nil), config.Command...),
			SubcommandMode: config.SubcommandMode,
		}
	}
	return Guard{runner: runner, timeout: config.Timeout}
}

// DecideContent sends a content candidate to armor and maps the result.
func (g Guard) DecideContent(ctx context.Context, candidate ingestion.ContentCandidate) (ingestion.Decision, error) {
	request := Request{
		CandidateID: string(candidate.ID),
		Kind:        string(ingestion.CandidateKindContent),
		Content:     string(candidate.Content),
		SourceURI:   candidate.SourceURI,
		MediaType:   candidate.MediaType,
		Provenance:  provenanceMetadata(candidate.Provenance),
	}
	return g.decide(ctx, candidate.ID, ingestion.CandidateKindContent, request), nil
}

// DecideToolCall sends a tool-call candidate to armor and maps the result.
func (g Guard) DecideToolCall(ctx context.Context, candidate ingestion.ToolCallCandidate) (ingestion.Decision, error) {
	request := Request{
		CandidateID: string(candidate.ID),
		Kind:        string(ingestion.CandidateKindToolCall),
		ToolName:    candidate.ToolName,
		Arguments:   json.RawMessage(append([]byte(nil), candidate.Arguments...)),
		TargetURI:   candidate.TargetURI,
		Provenance:  provenanceMetadata(candidate.Provenance),
	}
	return g.decide(ctx, candidate.ID, ingestion.CandidateKindToolCall, request), nil
}

func (g Guard) decide(ctx context.Context, id ingestion.CandidateID, kind ingestion.CandidateKind, request Request) ingestion.Decision {
	if ctx == nil {
		ctx = context.Background()
	}
	if g.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.timeout)
		defer cancel()
	}
	if g.runner == nil {
		return failClosed(id, kind, "armor unavailable")
	}
	if err := ctx.Err(); err != nil {
		return failClosed(id, kind, err.Error())
	}

	response, err := g.runner.Run(ctx, request)
	if err != nil {
		return failClosed(id, kind, err.Error())
	}
	if err := ctx.Err(); err != nil {
		return failClosed(id, kind, err.Error())
	}
	return mapResponse(id, kind, response)
}

func mapResponse(id ingestion.CandidateID, kind ingestion.CandidateKind, response Response) ingestion.Decision {
	if strings.TrimSpace(response.Decision) == "" && strings.TrimSpace(response.Verdict) != "" {
		switch strings.ToLower(strings.TrimSpace(response.Verdict)) {
		case "pass", "advisory":
			response.Decision = string(ingestion.DecisionAllow)
			if strings.TrimSpace(response.Reason) == "" {
				response.Reason = strings.TrimSpace(response.Message)
			}
		case "block":
			response.Decision = string(ingestion.DecisionBlock)
			if strings.TrimSpace(response.Reason) == "" {
				reason := strings.TrimSpace(response.Message)
				if reason == "" {
					reason = strings.TrimSpace(response.SignalID)
				}
				response.Reason = reason
			}
			if len(response.Findings) == 0 && (response.SignalID != "" || response.Message != "") {
				response.Findings = []Finding{
					{
						RuleID:   strings.TrimSpace(response.SignalID),
						Summary:  strings.TrimSpace(response.Message),
						Category: strings.TrimSpace(response.SignalID),
						Message:  strings.TrimSpace(response.Message),
					},
				}
			}
		case "error":
			response.Decision = "error"
			if strings.TrimSpace(response.Reason) == "" {
				response.Reason = strings.TrimSpace(response.Message)
			}
		default:
			response.Decision = "error"
		}
	}

	metadata := cloneMetadata(response.Metadata)
	addWarnings(metadata, response.Warnings)
	addFindings(metadata, response.Findings)

	switch strings.ToLower(strings.TrimSpace(response.Decision)) {
	case "allow", "ok", "clean", "pass":
		if len(response.Findings) > 0 {
			return findingDecision(id, kind, ingestion.DecisionBlock, response, metadata)
		}
		return ingestion.Decision{
			CandidateID: id,
			Kind:        kind,
			Outcome:     ingestion.DecisionAllow,
			Reason:      "",
			Metadata:    metadata,
		}
	case "block", "deny", "flag", "flagged":
		return findingDecision(id, kind, ingestion.DecisionBlock, response, metadata)
	case "quarantine":
		return findingDecision(id, kind, ingestion.DecisionQuarantine, response, metadata)
	case "error", "fail", "failed":
		return failClosedWithMetadata(id, kind, reasonOrDefault(response.Reason, "armor error"), metadata)
	default:
		return failClosedWithMetadata(id, kind, "malformed armor decision", metadata)
	}
}

func findingDecision(id ingestion.CandidateID, kind ingestion.CandidateKind, outcome ingestion.DecisionOutcome, response Response, metadata map[string]string) ingestion.Decision {
	return ingestion.Decision{
		CandidateID: id,
		Kind:        kind,
		Outcome:     outcome,
		Reason:      reasonOrDefault(response.Reason, firstFindingMessage(response.Findings)),
		Metadata:    metadata,
	}
}

func failClosed(id ingestion.CandidateID, kind ingestion.CandidateKind, reason string) ingestion.Decision {
	return failClosedWithMetadata(id, kind, reason, nil)
}

func failClosedWithMetadata(id ingestion.CandidateID, kind ingestion.CandidateKind, reason string, metadata map[string]string) ingestion.Decision {
	return ingestion.Decision{
		CandidateID: id,
		Kind:        kind,
		Outcome:     ingestion.DecisionBlock,
		Reason:      "fail closed: " + strings.TrimSpace(reason),
		Metadata:    metadata,
	}
}

func provenanceMetadata(provenance ingestion.Provenance) map[string]string {
	metadata := map[string]string{}
	if strings.TrimSpace(provenance.TaskID) != "" {
		metadata["task_id"] = strings.TrimSpace(provenance.TaskID)
	}
	if strings.TrimSpace(provenance.Executor) != "" {
		metadata["executor"] = strings.TrimSpace(provenance.Executor)
	}
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

func cloneMetadata(input map[string]string) map[string]string {
	if len(input) == 0 {
		return map[string]string{}
	}
	output := make(map[string]string, len(input))
	for key, value := range input {
		output[key] = value
	}
	return output
}

func addWarnings(metadata map[string]string, warnings []string) {
	normalized := normalizeList(warnings)
	if len(normalized) > 0 {
		metadata["warnings"] = strings.Join(normalized, ",")
	}
}

func addFindings(metadata map[string]string, findings []Finding) {
	if len(findings) == 0 {
		return
	}

	categories := make([]string, 0, len(findings))
	severities := make([]string, 0, len(findings))
	for _, finding := range findings {
		cat := strings.TrimSpace(finding.Category)
		if cat == "" {
			cat = strings.TrimSpace(finding.RuleID)
		}
		if cat != "" {
			categories = append(categories, cat)
		}
		if severity := strings.TrimSpace(finding.Severity); severity != "" {
			severities = append(severities, severity)
		}
	}
	if len(categories) > 0 {
		metadata["finding_categories"] = strings.Join(sortedUnique(categories), ",")
	}
	if len(severities) > 0 {
		metadata["finding_severities"] = strings.Join(sortedUnique(severities), ",")
	}
}

func normalizeList(values []string) []string {
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			normalized = append(normalized, trimmed)
		}
	}
	return sortedUnique(normalized)
}

func sortedUnique(values []string) []string {
	sort.Strings(values)
	out := values[:0]
	var previous string
	for index, value := range values {
		if index == 0 || value != previous {
			out = append(out, value)
			previous = value
		}
	}
	return out
}

func reasonOrDefault(reason, fallback string) string {
	if trimmed := strings.TrimSpace(reason); trimmed != "" {
		return trimmed
	}
	if trimmed := strings.TrimSpace(fallback); trimmed != "" {
		return trimmed
	}
	return "armor finding"
}

func firstFindingMessage(findings []Finding) string {
	for _, finding := range findings {
		if message := strings.TrimSpace(finding.Message); message != "" {
			return message
		}
		if summary := strings.TrimSpace(finding.Summary); summary != "" {
			return summary
		}
		if category := strings.TrimSpace(finding.Category); category != "" {
			return category
		}
		if ruleID := strings.TrimSpace(finding.RuleID); ruleID != "" {
			return ruleID
		}
	}
	return ""
}
