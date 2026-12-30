package supervisor

import (
	"context"
	"strings"
)

type goalIDContextKey struct{}

// WithGoalID attaches goalID to ctx so outbound Reporter implementations (such
// as Telegram plaintext and envelope reporters) can route reports to the
// originating chat and cache outbound message IDs against the goal without
// relying on brittle substring heuristics in rendered report text.
func WithGoalID(ctx context.Context, goalID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmed := strings.TrimSpace(goalID)
	if trimmed == "" {
		return ctx
	}
	return context.WithValue(ctx, goalIDContextKey{}, trimmed)
}

// GoalIDFromContext extracts the goalID attached via WithGoalID, or returns ""
// when none is present.
func GoalIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(goalIDContextKey{}).(string)
	return v
}
