package telegram

import (
	"container/list"
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/tkdtaylor/agent-builder/internal/supervisor"
)

// DefaultMaxGoalCacheEntries bounds the shared (chatID, msgID) -> goalID map so
// long-running daemons cannot accumulate unbounded entries in memory.
const DefaultMaxGoalCacheEntries = 4096

type chatMessageKey struct {
	chatID int64
	msgID  int64
}

type goalMessageEntry struct {
	key    chatMessageKey
	goalID string
}

type goalChatEntry struct {
	goalID string
	chatID string
}

// GoalCache is a concurrency-safe, bounded LRU cache shared between the inbound
// Telegram Adapter and outbound Telegram Reporters (PlaintextReporter and
// ReplyAdapter). It maps (chatID, messageID) pairs to GoalIDs so operator
// replies to bot clarification/plan/sub-goal prompts thread the right GoalID,
// and tracks each GoalID's originating chatID for per-chat outbound routing.
type GoalCache struct {
	mu         sync.Mutex
	maxEntries int

	msgLRU   *list.List
	msgItems map[chatMessageKey]*list.Element

	goalLRU   *list.List
	goalItems map[string]*list.Element

	lastChatID string
}

// NewGoalCache constructs a bounded GoalCache. When maxEntries <= 0,
// DefaultMaxGoalCacheEntries (4096) is used.
func NewGoalCache(maxEntries int) *GoalCache {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxGoalCacheEntries
	}
	return &GoalCache{
		maxEntries: maxEntries,
		msgLRU:     list.New(),
		msgItems:   make(map[chatMessageKey]*list.Element),
		goalLRU:    list.New(),
		goalItems:  make(map[string]*list.Element),
	}
}

// PutMessage records (chatID, msgID) -> goalID, evicting the least-recently-used
// entry if capacity is exceeded. When chatID != 0, it also binds goalID to chatID.
func (c *GoalCache) PutMessage(chatID, msgID int64, goalID string) {
	if c == nil {
		return
	}
	trimmedGoal := strings.TrimSpace(goalID)
	if trimmedGoal == "" || msgID == 0 {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	key := chatMessageKey{chatID: chatID, msgID: msgID}
	if elem, ok := c.msgItems[key]; ok {
		elem.Value.(*goalMessageEntry).goalID = trimmedGoal
		c.msgLRU.MoveToFront(elem)
	} else {
		elem := c.msgLRU.PushFront(&goalMessageEntry{key: key, goalID: trimmedGoal})
		c.msgItems[key] = elem
		for c.msgLRU.Len() > c.maxEntries {
			oldest := c.msgLRU.Back()
			if oldest == nil {
				break
			}
			c.msgLRU.Remove(oldest)
			delete(c.msgItems, oldest.Value.(*goalMessageEntry).key)
		}
	}

	if chatID != 0 {
		c.bindGoalChatLocked(trimmedGoal, strconv.FormatInt(chatID, 10))
	} else {
		c.bindGoalChatLocked(trimmedGoal, "")
	}
}

// LookupGoal returns the goalID recorded for (chatID, msgID), if present.
// Lookups are strictly scoped by chatID so colliding message IDs from different
// chats never cross-match.
func (c *GoalCache) LookupGoal(chatID, msgID int64) (string, bool) {
	if c == nil || msgID == 0 {
		return "", false
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.msgItems[chatMessageKey{chatID: chatID, msgID: msgID}]
	if !ok {
		return "", false
	}
	c.msgLRU.MoveToFront(elem)
	return elem.Value.(*goalMessageEntry).goalID, true
}

// BindGoalChat associates goalID with its originating Telegram chatID string.
func (c *GoalCache) BindGoalChat(goalID, chatID string) {
	if c == nil {
		return
	}
	trimmedGoal := strings.TrimSpace(goalID)
	trimmedChat := strings.TrimSpace(chatID)
	if trimmedGoal == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.bindGoalChatLocked(trimmedGoal, trimmedChat)
	if trimmedChat != "" {
		c.lastChatID = trimmedChat
	}
}

func (c *GoalCache) bindGoalChatLocked(goalID, chatID string) {
	if elem, ok := c.goalItems[goalID]; ok {
		entry := elem.Value.(*goalChatEntry)
		if chatID != "" {
			entry.chatID = chatID
		}
		c.goalLRU.MoveToFront(elem)
		return
	}
	elem := c.goalLRU.PushFront(&goalChatEntry{goalID: goalID, chatID: chatID})
	c.goalItems[goalID] = elem
	for c.goalLRU.Len() > c.maxEntries {
		oldest := c.goalLRU.Back()
		if oldest == nil {
			break
		}
		c.goalLRU.Remove(oldest)
		delete(c.goalItems, oldest.Value.(*goalChatEntry).goalID)
	}
}

// RecordInboundChat records the most recent inbound chatID seen by the adapter.
func (c *GoalCache) RecordInboundChat(chatID string) {
	if c == nil {
		return
	}
	trimmed := strings.TrimSpace(chatID)
	if trimmed == "" {
		return
	}
	c.mu.Lock()
	c.lastChatID = trimmed
	c.mu.Unlock()
}

// ChatForGoal returns the originating Telegram chatID recorded for goalID.
func (c *GoalCache) ChatForGoal(goalID string) (string, bool) {
	if c == nil {
		return "", false
	}
	trimmed := strings.TrimSpace(goalID)
	if trimmed == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.goalItems[trimmed]
	if !ok {
		return "", false
	}
	entry := elem.Value.(*goalChatEntry)
	if entry.chatID == "" {
		return "", false
	}
	return entry.chatID, true
}

// LastChatID returns the most recently observed inbound chatID, or "".
func (c *GoalCache) LastChatID() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastChatID
}

// Len returns the current number of cached (chatID, msgID) -> goalID entries.
func (c *GoalCache) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.msgLRU.Len()
}

// KnownGoalIDs returns known goalIDs sorted longest-first for fallback report
// text correlation when ctx carries no explicit goalID.
func (c *GoalCache) KnownGoalIDs() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	ids := make([]string, 0, len(c.goalItems))
	for id := range c.goalItems {
		ids = append(ids, id)
	}
	c.mu.Unlock()

	sort.Slice(ids, func(i, j int) bool {
		if len(ids[i]) != len(ids[j]) {
			return len(ids[i]) > len(ids[j])
		}
		return ids[i] < ids[j]
	})
	return ids
}

// WithGoalID attaches goalID to ctx for outbound Telegram report correlation.
func WithGoalID(ctx context.Context, goalID string) context.Context {
	return supervisor.WithGoalID(ctx, goalID)
}

// GoalIDFromContext extracts any goalID attached to ctx via WithGoalID.
func GoalIDFromContext(ctx context.Context) string {
	return supervisor.GoalIDFromContext(ctx)
}

var (
	tgGoalIDPattern     = regexp.MustCompile(`\btg--?\d+-\d+\b`)
	quotedGoalIDPattern = regexp.MustCompile(`(?i)\bgoal\s+"([^"\s]+)"`)
	replyCmdGoalPattern = regexp.MustCompile(`'(?:confirm|approve|deny)\s+([^'\s]+)`)
	statusGoalPattern   = regexp.MustCompile(`(?m)^status\s+([^:\s]+):`)
	escalateGoalPattern = regexp.MustCompile(`needs-human:\s+goal\s+(\S+)\s+escalated`)
)

func resolveReportGoalID(ctx context.Context, text string, cache *GoalCache) string {
	if id := supervisor.GoalIDFromContext(ctx); id != "" {
		return id
	}
	if text == "" {
		return ""
	}
	if cache != nil {
		for _, known := range cache.KnownGoalIDs() {
			if containsTokenBoundary(text, known) {
				return known
			}
		}
	}
	if m := tgGoalIDPattern.FindString(text); m != "" {
		return m
	}
	for _, pat := range []*regexp.Regexp{
		replyCmdGoalPattern,
		quotedGoalIDPattern,
		escalateGoalPattern,
		statusGoalPattern,
	} {
		if sub := pat.FindStringSubmatch(text); len(sub) == 2 && sub[1] != "" {
			return sub[1]
		}
	}
	return ""
}

func containsTokenBoundary(text, token string) bool {
	if token == "" {
		return false
	}
	start := 0
	for {
		idx := strings.Index(text[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(token)
		leftOK := pos == 0 || !isGoalTokenChar(text[pos-1])
		rightOK := end == len(text) || !isGoalTokenChar(text[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

func isGoalTokenChar(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '-' || b == '_'
}
