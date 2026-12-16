package utils

import (
	"fmt"
	"strings"
	"testing"
)

// CN keeps what it merged, and a kept result is the same as a new merge.
func TestCNKeepsItsResults(t *testing.T) {
	cnCache.Clear()
	cnCacheSize.Store(0)
	cases := [][]any{
		{"px-2 py-1 bg-red-500", "p-3 bg-blue-500"},
		{"flex! h-4", map[string]bool{"hidden!": true, "block": false}},
		{"text-sm", []string{"text-lg", ""}, nil},
	}
	for _, classes := range cases {
		first := CN(classes...)
		key := strings.Join(flattenClasses(classes), "\x00")
		kept, ok := cnCache.Load(key)
		if !ok {
			t.Fatalf("CN(%v) kept nothing", classes)
		}
		if kept != first || CN(classes...) != first || cn(flattenClasses(classes)) != first {
			t.Errorf("CN(%v): first %q, kept %q, again %q", classes, first, kept, CN(classes...))
		}
	}
	if got := CN("px-2 py-1 bg-red-500", "p-3 bg-blue-500"); got != "p-3 bg-blue-500" {
		t.Errorf("merge = %q, want %q", got, "p-3 bg-blue-500")
	}
}

// Class lists built from values can't make the cache grow without end.
func TestCNCacheStartsOverAtItsLimit(t *testing.T) {
	cnCache.Clear()
	cnCacheSize.Store(0)
	for i := 0; i < cnCacheLimit+10; i++ {
		CN(fmt.Sprintf("w-[%dpx]", i))
	}
	kept := 0
	cnCache.Range(func(_, _ any) bool { kept++; return true })
	if kept > cnCacheLimit {
		t.Errorf("kept %d results, limit %d", kept, cnCacheLimit)
	}
	if kept == 0 {
		t.Error("kept nothing after starting over")
	}
}
