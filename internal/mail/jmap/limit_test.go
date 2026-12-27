package jmap

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCountItems(t *testing.T) {
	for data, want := range map[string]int{
		`{"list":[{"id":"a"},{}]}`:          4,
		`{"text":"{ [ \" { [ \\"}`:          1,
		`{"text":"\\\\","more":[1,[2],{}]}`: 4,
		`"{"`:                               0,
	} {
		if got := countItems([]byte(data)); got != want {
			t.Errorf("countItems(%s) = %d, want %d", data, got, want)
		}
	}
}

// Empty items are small to send and large in memory.
func TestResponseWithTooManyItemsIsRefused(t *testing.T) {
	answer := func(items int) *Responses {
		list := strings.TrimSuffix(strings.Repeat("{},", items), ",")
		return &Responses{List: []Response{{Name: "Email/get", Args: json.RawMessage(`{"list":[` + list + `]}`), CallID: "0"}}}
	}
	var emails GetResponse[Email]
	if err := answer(maxResponseItems).Get("0", &emails); !errors.Is(err, ErrTooMuch) {
		t.Errorf("%d items: %d emails, %v; want ErrTooMuch", maxResponseItems, len(emails.List), err)
	}
	if err := answer(1000).Get("0", &emails); err != nil || len(emails.List) != 1000 {
		t.Errorf("1000 items: %d emails, %v", len(emails.List), err)
	}
}

func TestClientReadsNoMoreThanItsLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", 1000))
	}))
	defer server.Close()
	client := &Client{HTTP: server.Client(), MaxRead: 2500}
	session := &Session{DownloadURL: server.URL + "/{blobId}"}
	for i, want := range []error{nil, nil, ErrTooMuch} {
		body, err := client.DownloadBlob(t.Context(), session, "a1", "b1", "photo", "image/png")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(body); !errors.Is(err, want) {
			t.Errorf("download %d: %v, want %v", i+1, err, want)
		}
		_ = body.Close()
	}
}
