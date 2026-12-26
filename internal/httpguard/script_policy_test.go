package httpguard

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPagesRunOnlyGoferScripts(t *testing.T) {
	directives := map[string]string{}
	for _, directive := range strings.Split(PagePolicy, ";") {
		name, sources, _ := strings.Cut(strings.TrimSpace(directive), " ")
		if _, twice := directives[name]; twice {
			t.Fatalf("page policy %q has %s twice; browsers ignore the second", PagePolicy, name)
		}
		directives[name] = sources
	}
	for name, want := range map[string]string{
		"script-src": "'self'", "object-src": "'none'", "base-uri": "'self'", "frame-ancestors": "'self'",
		"connect-src": "'self'", "form-action": "'self'", "style-src": "'self' 'unsafe-inline'",
	} {
		if directives[name] != want {
			t.Fatalf("page policy %q has %s %q, want %q", PagePolicy, name, directives[name], want)
		}
	}
}

func TestScriptPolicyReportsAreLoggedBriefly(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	scriptPolicyReports.Lock()
	scriptPolicyReports.count = 0
	scriptPolicyReports.Unlock()

	body := `{"csp-report":{"document-uri":"https://gofer.example/settings","blocked-uri":"inline","effective-directive":"script-src-attr","source-file":"https://gofer.example/settings","line-number":12,"script-sample":"wizardGo(2)\nnext line"}}`
	rec := httptest.NewRecorder()
	handleScriptPolicyReport(rec, httptest.NewRequest(http.MethodPost, ScriptPolicyReportPath, strings.NewReader(body)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("report = %d", rec.Code)
	}
	line := logged.String()
	if !strings.Contains(line, "script-src-attr blocked inline on https://gofer.example/settings") || strings.Count(strings.TrimSpace(line), "\n") != 0 {
		t.Fatalf("logged %q", line)
	}

	// A flood of reports is cut off.
	logged.Reset()
	for range 3 * scriptPolicyReportsPerMinute {
		handleScriptPolicyReport(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, ScriptPolicyReportPath, strings.NewReader(body)))
	}
	if n := strings.Count(logged.String(), "page policy:"); n >= scriptPolicyReportsPerMinute {
		t.Fatalf("logged %d reports in a minute", n)
	}
	if rec := httptest.NewRecorder(); func() int {
		handleScriptPolicyReport(rec, httptest.NewRequest(http.MethodGet, ScriptPolicyReportPath, nil))
		return rec.Code
	}() != http.StatusMethodNotAllowed {
		t.Fatal("GET accepted")
	}
}
