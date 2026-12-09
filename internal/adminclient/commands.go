package adminclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// command is one parsed command line.
type command struct {
	words   []string // such as "users list" or "groups members add"
	target  string   // the person or group it's about
	ids     []string // people by ID or username, for members
	options map[string]string
	file    string
	accept  []string
	signOut bool
	json    bool
}

func (c command) is(words ...string) bool { return slices.Equal(c.words, words) }

// commands are every command, with the options each takes, and how many
// words name it.
var commands = []struct {
	words   []string
	options []string
	target  bool
	ids     bool
}{
	{[]string{"users", "list"}, []string{"search", "status", "group"}, false, false},
	{[]string{"users", "show"}, nil, true, false},
	{[]string{"users", "disable"}, nil, true, false},
	{[]string{"users", "enable"}, nil, true, false},
	{[]string{"users", "invite"}, []string{"username", "name", "group"}, false, false},
	{[]string{"groups", "list"}, nil, false, false},
	{[]string{"groups", "members", "add"}, []string{"file", "accept", "sign-out"}, true, true},
	{[]string{"groups", "members", "remove"}, []string{"file", "accept", "sign-out"}, true, true},
}

// parse reads args, the words after "admin". Options may come before or
// after the other words, as --name value or --name=value.
func parse(args []string) (command, error) {
	var words, options []string
	for i := 0; i < len(args); i++ {
		if strings.HasPrefix(args[i], "--") {
			name, value, hasValue := strings.Cut(strings.TrimPrefix(args[i], "--"), "=")
			if name == "json" || name == "sign-out" {
				if hasValue {
					return command{}, fmt.Errorf("--%s takes no value", name)
				}
				options = append(options, name, "")
				continue
			}
			if !hasValue {
				if i+1 >= len(args) {
					return command{}, fmt.Errorf("--%s needs a value", name)
				}
				i++
				value = args[i]
			}
			options = append(options, name, value)
			continue
		}
		words = append(words, args[i])
	}
	for _, known := range commands {
		if len(words) < len(known.words) || !slices.Equal(words[:len(known.words)], known.words) {
			continue
		}
		c := command{words: known.words, options: map[string]string{}}
		rest := words[len(known.words):]
		if known.target {
			if len(rest) == 0 {
				return c, fmt.Errorf("%s needs whom it's about", strings.Join(known.words, " "))
			}
			c.target, rest = rest[0], rest[1:]
		}
		if known.ids {
			c.ids = rest
		} else if len(rest) > 0 {
			return c, fmt.Errorf("%s doesn't take %q", strings.Join(known.words, " "), strings.Join(rest, " "))
		}
		for i := 0; i < len(options); i += 2 {
			name, value := options[i], options[i+1]
			switch {
			case name == "json":
				c.json = true
			case !slices.Contains(known.options, name):
				return c, fmt.Errorf("%s doesn't take --%s", strings.Join(known.words, " "), name)
			case name == "sign-out":
				c.signOut = true
			case name == "file":
				c.file = value
			case name == "accept":
				for code := range strings.SplitSeq(value, ",") {
					if code = strings.TrimSpace(code); code != "" {
						c.accept = append(c.accept, code)
					}
				}
			default:
				if _, twice := c.options[name]; twice {
					return c, fmt.Errorf("--%s is there twice", name)
				}
				c.options[name] = value
			}
		}
		if c.is("users", "invite") && (c.options["username"] == "" || c.options["name"] == "") {
			return c, errors.New("users invite needs --username and --name")
		}
		if known.ids && len(c.ids) == 0 && c.file == "" {
			return c, fmt.Errorf("%s needs people, or --file", strings.Join(known.words, " "))
		}
		return c, nil
	}
	return command{}, fmt.Errorf("unknown command %q", strings.Join(words, " "))
}

// output writes answers: as JSON with --json, otherwise as text.
type output struct {
	stdout, stderr io.Writer
	json           bool
}

func (o output) writeJSON(value any) {
	encoder := json.NewEncoder(o.stdout)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(value)
}

// fail reports err and returns the exit code it calls for.
func (o output) fail(err error, c command) int {
	var refused *refusal
	if errors.As(err, &refused) && slices.Contains([]string{"two_step", "sign_in_methods", "policy_impact"}, refused.Code) {
		_, _ = fmt.Fprintf(o.stderr, "gofer admin: %s\n", refused.Message)
		writeConfirmation(o.stderr, refused.Code, refused.Details)
		// A background job can't accept anything but two-step sign-in for
		// everyone it changes; the server's message says to go 200 at a
		// time instead.
		if len(c.ids) <= maxAtOnce || refused.Code == "two_step" {
			accept := strings.Join(append(slices.Clone(c.accept), refused.Code), ",")
			_, _ = fmt.Fprintf(o.stderr, "\nNothing changed. To go ahead, run it again with --accept %s.\n", accept)
		}
		return exitConfirm
	}
	_, _ = fmt.Fprintf(o.stderr, "gofer admin: %v\n", err)
	return exitFailed
}

// person is what the commands show of someone.
type person struct {
	ID           string     `json:"id"`
	Username     string     `json:"username"`
	Status       string     `json:"status"`
	Kind         string     `json:"kind"`
	CreatedAt    time.Time  `json:"created_at"`
	LastSignInAt *time.Time `json:"last_sign_in_at"`
	CantSignIn   bool       `json:"cant_sign_in"`
	Deleting     bool       `json:"deleting"`
}

type group struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Members     int    `json:"members"`
	Version     int64  `json:"version"`
}

func (c command) run(ctx context.Context, a *api, o output) int {
	switch {
	case c.is("users", "list"):
		return c.listUsers(ctx, a, o)
	case c.is("users", "show"):
		id, err := a.resolve(ctx, c.target)
		if err != nil {
			return o.fail(err, c)
		}
		var answer struct {
			Data json.RawMessage `json:"data"`
		}
		if _, err := a.do(ctx, http.MethodGet, "/users/"+url.PathEscape(id), nil, &answer); err != nil {
			return o.fail(err, c)
		}
		if o.json {
			o.writeJSON(answer.Data)
			return 0
		}
		writeFlat(o.stdout, answer.Data)
		return 0
	case c.is("users", "disable"), c.is("users", "enable"):
		return c.changeStatus(ctx, a, o)
	case c.is("users", "invite"):
		return c.invite(ctx, a, o)
	case c.is("groups", "list"):
		items, err := a.all(ctx, "/groups", url.Values{})
		if err != nil {
			return o.fail(err, c)
		}
		if o.json {
			o.writeJSON(items)
			return 0
		}
		table := tabwriter.NewWriter(o.stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(table, "NAME\tID\tMEMBERS")
		for _, raw := range items {
			var found group
			_ = json.Unmarshal(raw, &found)
			_, _ = fmt.Fprintf(table, "%s\t%s\t%d\n", printable(found.Name), found.ID, found.Members)
		}
		_ = table.Flush()
		return 0
	default:
		return c.changeMembers(ctx, a, o)
	}
}

func (c command) listUsers(ctx context.Context, a *api, o output) int {
	query := url.Values{}
	for _, name := range []string{"search", "status", "group"} {
		if value, ok := c.options[name]; ok {
			query.Set(name, value)
		}
	}
	items, err := a.all(ctx, "/users", query)
	if err != nil {
		return o.fail(err, c)
	}
	if o.json {
		o.writeJSON(items)
		return 0
	}
	table := tabwriter.NewWriter(o.stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "USERNAME\tID\tSTATUS\tLAST SIGN-IN")
	for _, raw := range items {
		var found person
		_ = json.Unmarshal(raw, &found)
		last := "never"
		if found.LastSignInAt != nil {
			last = found.LastSignInAt.Local().Format("2006-01-02 15:04")
		}
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", printable(found.Username), found.ID, found.Status, last)
	}
	_ = table.Flush()
	return 0
}

// resolve returns the ID of the person target names: their ID, or else
// their exact username.
func (a *api) resolve(ctx context.Context, target string) (string, error) {
	_, err := a.do(ctx, http.MethodGet, "/users/"+url.PathEscape(target), nil, nil)
	var refused *refusal
	if err == nil || !errors.As(err, &refused) || refused.Status != http.StatusNotFound {
		return target, err
	}
	items, listErr := a.all(ctx, "/users", url.Values{"search": {target}})
	if listErr != nil {
		return "", listErr
	}
	for _, raw := range items {
		var found person
		if json.Unmarshal(raw, &found) == nil && strings.EqualFold(found.Username, target) {
			return found.ID, nil
		}
	}
	return "", err
}

// resolveAll returns the IDs of the people names names, each an ID or
// a username, reading the people list once instead of asking about each
// person. A name that matches nobody the token can see stops it, naming
// them, before anything changes.
func (a *api) resolveAll(ctx context.Context, names []string) ([]string, error) {
	items, err := a.all(ctx, "/users", url.Values{})
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	byUsername := map[string]string{}
	for _, raw := range items {
		var found person
		if json.Unmarshal(raw, &found) == nil {
			ids[found.ID] = true
			byUsername[strings.ToLower(found.Username)] = found.ID
		}
	}
	resolved := make([]string, 0, len(names))
	var unknown []string
	for _, name := range names {
		switch id, isUsername := byUsername[strings.ToLower(name)]; {
		case ids[name]:
			resolved = append(resolved, name)
		case isUsername:
			resolved = append(resolved, id)
		default:
			unknown = append(unknown, printable(name))
		}
	}
	if len(unknown) > 0 {
		text := strings.Join(unknown[:min(len(unknown), 10)], ", ")
		if len(unknown) > 10 {
			text += fmt.Sprintf(" and %d more", len(unknown)-10)
		}
		return nil, fmt.Errorf("nobody has the ID or username %s; nothing changed", text)
	}
	return resolved, nil
}

func (c command) changeStatus(ctx context.Context, a *api, o output) int {
	id, err := a.resolve(ctx, c.target)
	if err != nil {
		return o.fail(err, c)
	}
	var answer struct {
		Data          person `json:"data"`
		Changed       bool   `json:"changed"`
		SessionsEnded *int64 `json:"sessions_ended"`
	}
	var raw json.RawMessage
	if _, err := a.do(ctx, http.MethodPost, "/users/"+url.PathEscape(id)+"/"+c.words[1], nil, &raw); err != nil {
		return o.fail(err, c)
	}
	if o.json {
		o.writeJSON(raw)
		return 0
	}
	_ = json.Unmarshal(raw, &answer)
	name := printable(answer.Data.Username)
	switch {
	case !answer.Changed:
		_, _ = fmt.Fprintf(o.stdout, "%s already was %sd.\n", name, c.words[1])
	case answer.SessionsEnded != nil && *answer.SessionsEnded > 0:
		_, _ = fmt.Fprintf(o.stdout, "%s is %sd, and %s ended.\n", name, c.words[1], count(int(*answer.SessionsEnded), "session"))
	default:
		_, _ = fmt.Fprintf(o.stdout, "%s is %sd.\n", name, c.words[1])
	}
	return 0
}

func (c command) invite(ctx context.Context, a *api, o output) int {
	body := map[string]string{"username": c.options["username"], "name": c.options["name"]}
	if value, ok := c.options["group"]; ok {
		body["group"] = value
	}
	var raw json.RawMessage
	if _, err := a.do(ctx, http.MethodPost, "/users", body, &raw); err != nil {
		return o.fail(err, c)
	}
	if o.json {
		o.writeJSON(raw)
		return 0
	}
	var answer struct {
		Data       person `json:"data"`
		Invitation struct {
			URL       string    `json:"url"`
			Token     string    `json:"token"`
			ExpiresAt time.Time `json:"expires_at"`
		} `json:"invitation"`
	}
	_ = json.Unmarshal(raw, &answer)
	_, _ = fmt.Fprintf(o.stdout, "Invited %s. Send them the address and the code; they work once, until %s.\nThis is the only time the code is shown.\n  Address: %s\n  Code:    %s\n",
		printable(answer.Data.Username), answer.Invitation.ExpiresAt.Local().Format("2006-01-02 15:04"), printable(answer.Invitation.URL), printable(answer.Invitation.Token))
	return 0
}

// maxAtOnce is how many people a change makes without a background job.
const maxAtOnce = 200

// pollEvery is how often a job is checked on.
var pollEvery = time.Second

func (c command) changeMembers(ctx context.Context, a *api, o output) int {
	path := "/groups/" + url.PathEscape(c.target) + "/members"
	done := "Added"
	if c.words[2] == "remove" {
		path += "/remove"
		done = "Removed"
	}
	ids, err := a.resolveAll(ctx, c.ids)
	if err != nil {
		return o.fail(err, c)
	}
	body := map[string]any{"user_ids": ids}
	if len(c.accept) > 0 {
		body["accept"] = c.accept
	}
	if c.signOut {
		body["sign_out"] = true
	}
	var raw json.RawMessage
	status, err := a.do(ctx, http.MethodPost, path, body, &raw)
	if err != nil {
		return o.fail(err, c)
	}
	if status == http.StatusAccepted {
		return c.followJob(ctx, a, o, raw, done)
	}
	if o.json {
		o.writeJSON(raw)
		return 0
	}
	var answer struct {
		Data    group `json:"data"`
		Changed []struct {
			ID       string `json:"id"`
			Username string `json:"username"`
		} `json:"changed"`
	}
	_ = json.Unmarshal(raw, &answer)
	if len(answer.Changed) == 0 {
		_, _ = fmt.Fprintf(o.stdout, "Nobody changed in %s: they already were that way.\n", printable(answer.Data.Name))
		return 0
	}
	names := make([]string, 0, len(answer.Changed))
	for _, changed := range answer.Changed {
		names = append(names, printable(changed.Username))
	}
	_, _ = fmt.Fprintf(o.stdout, "%s %s, in %s: %s\n", done, count(len(names), "person"), printable(answer.Data.Name), strings.Join(names, ", "))
	return 0
}

// followJob waits for the job a change started, saying how far it got,
// and then what it did.
func (c command) followJob(ctx context.Context, a *api, o output, started json.RawMessage, done string) int {
	var answer struct {
		Job struct {
			ID     string `json:"id"`
			People int    `json:"people"`
		} `json:"job"`
	}
	_ = json.Unmarshal(started, &answer)
	_, _ = fmt.Fprintf(o.stderr, "Changing %s in the background (job %s)...\n", count(answer.Job.People, "person"), answer.Job.ID)
	last := -1
	for {
		var raw json.RawMessage
		if _, err := a.do(ctx, http.MethodGet, "/jobs/"+url.PathEscape(answer.Job.ID), nil, &raw); err != nil {
			return o.fail(err, c)
		}
		var job struct {
			Data struct {
				State string `json:"state"`
				Done  int    `json:"done"`
				Total int    `json:"total"`
				Error string `json:"error"`
			} `json:"data"`
			Result *struct {
				Changed int `json:"changed"`
				LeftOut []struct {
					ID       string `json:"id"`
					Username string `json:"username"`
					Reason   string `json:"reason"`
				} `json:"left_out"`
			} `json:"result"`
		}
		_ = json.Unmarshal(raw, &job)
		switch job.Data.State {
		case "running", "stopping", "paused":
			if job.Data.Done != last {
				last = job.Data.Done
				_, _ = fmt.Fprintf(o.stderr, "  %d of %d\n", job.Data.Done, job.Data.Total)
			}
			select {
			case <-ctx.Done():
				_, _ = fmt.Fprintf(o.stderr, "gofer admin: stopped waiting; job %s goes on on the server.\n", answer.Job.ID)
				return exitFailed
			case <-time.After(pollEvery):
			}
			continue
		}
		if o.json {
			o.writeJSON(raw)
		} else if job.Result != nil {
			_, _ = fmt.Fprintf(o.stdout, "%s %s.\n", done, count(job.Result.Changed, "person"))
			for _, left := range job.Result.LeftOut {
				name := printable(left.Username)
				if name == "" {
					name = left.ID
				}
				_, _ = fmt.Fprintf(o.stdout, "  left out %s: %s\n", name, left.Reason)
			}
		}
		if job.Data.State != "done" {
			_, _ = fmt.Fprintf(o.stderr, "gofer admin: the job ended %s: %s\n", job.Data.State, job.Data.Error)
			return exitFailed
		}
		return 0
	}
}

// writeConfirmation says what a change waiting to be accepted would do.
func writeConfirmation(w io.Writer, code string, raw json.RawMessage) {
	var details struct {
		People           int                         `json:"people"`
		SessionsToEnd    int                         `json:"sessions_to_end"`
		WithoutApp       []struct{ Username string } `json:"without_app"`
		WithoutAppTotal  int                         `json:"without_app_total"`
		LeftWithout      []struct{ Username string } `json:"left_without_sign_in"`
		LeftWithoutTotal int                         `json:"left_without_sign_in_total"`
		Losses           []struct {
			Setting  string                      `json:"setting"`
			What     string                      `json:"what"`
			People   int                         `json:"people"`
			Examples []struct{ Username string } `json:"examples"`
		} `json:"losses"`
	}
	if json.Unmarshal(raw, &details) != nil {
		return
	}
	names := func(people []struct{ Username string }, total int) string {
		var list []string
		for _, one := range people {
			list = append(list, printable(one.Username))
		}
		text := strings.Join(list, ", ")
		if more := total - len(list); more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
		return text
	}
	switch code {
	case "two_step":
		_, _ = fmt.Fprintf(w, "  %s would need two-step sign-in.\n", count(details.People, "person"))
		if details.WithoutAppTotal > 0 {
			_, _ = fmt.Fprintf(w, "  Without an authenticator app yet: %s\n", names(details.WithoutApp, details.WithoutAppTotal))
		}
	case "sign_in_methods":
		_, _ = fmt.Fprintf(w, "  %s would lose a way to sign in.\n", count(details.People, "person"))
		if details.LeftWithoutTotal > 0 {
			_, _ = fmt.Fprintf(w, "  Left without any way to sign in: %s\n", names(details.LeftWithout, details.LeftWithoutTotal))
		}
	case "policy_impact":
		for _, loss := range details.Losses {
			_, _ = fmt.Fprintf(w, "  %s (%s): %s", loss.Setting, loss.What, count(loss.People, "person"))
			if len(loss.Examples) > 0 {
				_, _ = fmt.Fprintf(w, ", such as %s", names(loss.Examples, 0))
			}
			_, _ = fmt.Fprintln(w)
		}
	}
	if details.SessionsToEnd > 0 {
		_, _ = fmt.Fprintf(w, "  With --sign-out, %s would end.\n", count(details.SessionsToEnd, "session"))
	}
}

// writeFlat writes a JSON object as "name: value" lines, in its order,
// with nested names joined by dots.
func writeFlat(w io.Writer, raw json.RawMessage) {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var walk func(prefix string)
	walk = func(prefix string) {
		token, err := decoder.Token()
		if err != nil {
			return
		}
		switch value := token.(type) {
		case json.Delim:
			if value == '{' {
				for decoder.More() {
					key, _ := decoder.Token()
					name, _ := key.(string)
					if prefix != "" {
						name = prefix + "." + name
					}
					walk(name)
				}
				_, _ = decoder.Token()
				return
			}
			var items []string
			for decoder.More() {
				var item json.RawMessage
				_ = decoder.Decode(&item)
				items = append(items, compact(item))
			}
			_, _ = decoder.Token()
			_, _ = fmt.Fprintf(w, "%s: %s\n", prefix, strings.Join(items, ", "))
		case nil:
			_, _ = fmt.Fprintf(w, "%s: -\n", prefix)
		default:
			_, _ = fmt.Fprintf(w, "%s: %s\n", prefix, printable(fmt.Sprint(value)))
		}
	}
	walk("")
}

// compact is a list item as text: a string as itself, anything else as
// JSON.
func compact(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return printable(text)
	}
	return printable(string(raw))
}

// count is n followed by noun, in the plural when n isn't 1.
func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	if noun == "person" {
		return fmt.Sprintf("%d people", n)
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// printable keeps control characters a name or a server could send from
// reaching the terminal, where they could rewrite what's on screen.
func printable(value string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '?'
		}
		return r
	}, value)
}
