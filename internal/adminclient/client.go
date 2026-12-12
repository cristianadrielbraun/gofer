// Package adminclient is "gofer admin users" and "gofer admin groups":
// managing people and groups on a Gofer server through its admin API,
// with a service account's token, from anywhere that reaches the server.
// It never opens Gofer's database, so the server's permission checks and
// its Activity log apply to every change it makes.
package adminclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// apiPath is where the admin API lives on a server.
const apiPath = "/api/admin/v1"

// Exit codes: 1 for a refusal or failure, 2 for a command that doesn't
// parse, and 3 for a change that waits to be accepted.
const (
	exitFailed  = 1
	exitUsage   = 2
	exitConfirm = 3
)

const usage = `Usage:
  gofer admin users list [--search <text>] [--status pending|active|disabled] [--group <group ID>] [--json]
  gofer admin users show <ID or username> [--json]
  gofer admin users disable <ID or username> [--json]
  gofer admin users enable <ID or username> [--json]
  gofer admin users invite --username <username> --name <name> [--group <group ID>] [--json]
  gofer admin groups list [--json]
  gofer admin groups members add <group ID> [<ID or username>...] [--file <path>] [--accept <codes>] [--sign-out] [--json]
  gofer admin groups members remove <group ID> [<ID or username>...] [--file <path>] [--accept <codes>] [--sign-out] [--json]

These commands manage a Gofer server through its admin API, with a token
from a service account on the console's Service accounts page:

  GOFER_ADMIN_URL         the server's address, such as https://mail.example.com
  GOFER_ADMIN_TOKEN       the token, or
  GOFER_ADMIN_TOKEN_FILE  a file that holds it

The token is never taken on the command line, where other people on the
computer and the shell's history could see it.

--file reads people one per line, - for standard input. People are
named by ID or by username. More than 200
people change in a background job on the server, which the command
follows until it's done.

When a change would take something from people, such as a way to sign
in, it prints what and changes nothing (exit code 3). Run it again with
--accept and the codes it names, separated by commas, to go ahead;
--sign-out also ends the sessions of people who'd need to sign in again.
`

// Run carries out "gofer admin users ..." and "gofer admin groups ...",
// args being the words after "admin". getenv reads the settings and client
// sends the requests; a nil client is http.DefaultClient's settings with
// a timeout.
func Run(ctx context.Context, args []string, getenv func(string) string, client *http.Client, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, usage)
		return exitUsage
	}
	if len(args) == 2 && (args[1] == "-h" || args[1] == "--help" || args[1] == "help") {
		_, _ = io.WriteString(stdout, usage)
		return 0
	}
	command, err := parse(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gofer admin: %v\n\n", err)
		_, _ = io.WriteString(stderr, usage)
		return exitUsage
	}
	api, err := connect(getenv, client, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "gofer admin: %v\n", err)
		return exitUsage
	}
	if command.file != "" {
		ids, err := readIDs(command.file, stdin)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "gofer admin: %v\n", err)
			return exitFailed
		}
		command.ids = append(command.ids, ids...)
	}
	out := output{stdout: stdout, stderr: stderr, json: command.json}
	return command.run(ctx, api, out)
}

// IsCommand reports whether args, the words after "admin", are one of
// these commands rather than another "gofer admin" command.
func IsCommand(args []string) bool {
	return len(args) > 0 && (args[0] == "users" || args[0] == "groups")
}

// api is a server's admin API, with a token.
type api struct {
	base   string
	token  string
	client *http.Client
}

// connect reads the server and the token from the settings. A token file
// keeps its first line, so an editor's trailing newline doesn't count.
func connect(getenv func(string) string, client *http.Client, stderr io.Writer) (*api, error) {
	server := strings.TrimRight(strings.TrimSpace(getenv("GOFER_ADMIN_URL")), "/")
	if server == "" {
		return nil, errors.New("set GOFER_ADMIN_URL to the server's address, such as https://mail.example.com")
	}
	address, err := url.Parse(server)
	if err != nil || (address.Scheme != "https" && address.Scheme != "http") || address.Host == "" || address.RawQuery != "" || address.Fragment != "" {
		return nil, fmt.Errorf("GOFER_ADMIN_URL %q isn't a server's address, such as https://mail.example.com", server)
	}
	if address.Scheme == "http" && !loopback(address.Hostname()) {
		_, _ = fmt.Fprintf(stderr, "gofer admin: warning: %s isn't https, so the token crosses the network unencrypted.\n", address.Host)
	}
	token := strings.TrimSpace(getenv("GOFER_ADMIN_TOKEN"))
	if path := strings.TrimSpace(getenv("GOFER_ADMIN_TOKEN_FILE")); path != "" {
		if token != "" {
			return nil, errors.New("set GOFER_ADMIN_TOKEN or GOFER_ADMIN_TOKEN_FILE, not both")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read GOFER_ADMIN_TOKEN_FILE: %w", err)
		}
		token, _, _ = strings.Cut(strings.TrimSpace(string(raw)), "\n")
		token = strings.TrimSpace(token)
	}
	if token == "" {
		return nil, errors.New("set GOFER_ADMIN_TOKEN, or GOFER_ADMIN_TOKEN_FILE, to a service account's token")
	}
	if client == nil {
		client = &http.Client{Timeout: time.Minute}
	}
	return &api{base: server + apiPath, token: token, client: client}, nil
}

// loopback reports whether host is this computer.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// refusal is the API's answer to a request it refused.
type refusal struct {
	Status    int
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Fields    map[string]string `json:"fields"`
	Details   json.RawMessage   `json:"details"`
	RequestID string            `json:"request_id"`
}

func (r *refusal) Error() string {
	text := r.Message
	if text == "" {
		text = fmt.Sprintf("the server answered %d", r.Status)
	}
	for field, problem := range r.Fields {
		text += fmt.Sprintf("\n  %s: %s", field, problem)
	}
	if r.RequestID != "" {
		text += fmt.Sprintf("\n  (request %s)", r.RequestID)
	}
	return text
}

// do sends a request to path, with body as JSON when it isn't nil, and
// reads a 2xx answer into into. Any other answer is a *refusal.
func (a *api) do(ctx context.Context, method, path string, body any, into any) (int, error) {
	var sent io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		sent = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, a.base+path, sent)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+a.token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "gofer-admin")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := a.client.Do(request)
	if err != nil {
		return 0, fmt.Errorf("reach the server: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return response.StatusCode, fmt.Errorf("read the server's answer: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		var answer struct {
			Error refusal `json:"error"`
		}
		_ = json.Unmarshal(raw, &answer)
		answer.Error.Status = response.StatusCode
		if answer.Error.RequestID == "" {
			answer.Error.RequestID = response.Header.Get("X-Request-ID")
		}
		return response.StatusCode, &answer.Error
	}
	if into != nil {
		if err := json.Unmarshal(raw, into); err != nil {
			return response.StatusCode, fmt.Errorf("read the server's answer: %w", err)
		}
	}
	return response.StatusCode, nil
}

// all reads every page of the list at path, query its filters.
func (a *api) all(ctx context.Context, path string, query url.Values) ([]json.RawMessage, error) {
	var items []json.RawMessage
	query.Set("limit", "200")
	for {
		var page struct {
			Data       []json.RawMessage `json:"data"`
			NextCursor string            `json:"next_cursor"`
		}
		if _, err := a.do(ctx, http.MethodGet, path+"?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		items = append(items, page.Data...)
		if page.NextCursor == "" {
			return items, nil
		}
		query.Set("cursor", page.NextCursor)
	}
}

// readIDs reads people's IDs or usernames one per line from path, or stdin for "-",
// leaving out blank lines.
func readIDs(path string, stdin io.Reader) ([]string, error) {
	var raw []byte
	var err error
	if path == "-" {
		raw, err = io.ReadAll(stdin)
	} else {
		raw, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("read the people: %w", err)
	}
	var ids []string
	for line := range strings.SplitSeq(string(raw), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			ids = append(ids, line)
		}
	}
	return ids, nil
}
