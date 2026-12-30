package router

import (
	"reflect"
	"testing"
)

// REQ-195-02: dead Router.ResolveExecutor is removed (live construction runs
// through internal/runtime.buildExecutorForEntry).
func TestRouterDoesNotExposeDeadResolveExecutor(t *testing.T) {
	routerType := reflect.TypeOf((*Router)(nil))
	if _, exists := routerType.MethodByName("ResolveExecutor"); exists {
		t.Fatal("REQ-195-02: dead Router.ResolveExecutor method must be removed")
	}
}
