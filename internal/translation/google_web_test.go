package translation

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}
}

// keyThenEcho serves the key, unless fetchKey fails first, and sends every text back as it came.
func keyThenEcho(fetchKey func(*http.Request) error) *GoogleWebConnector {
	return NewGoogleWebConnector(&http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			if err := fetchKey(r); err != nil {
				return nil, err
			}
			return answer(r, `{"x-goog-api-key":"abcdefghijklmnopqrstuvwx"}`), nil
		}
		var payload []json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			return nil, err
		}
		var inner []json.RawMessage
		if err := json.Unmarshal(payload[0], &inner); err != nil {
			return nil, err
		}
		return answer(r, `[`+string(inner[0])+`,["en"]]`), nil
	})})
}

// Closing a message, or asking twice, ends the first request while it fetches the key.
func TestATranslationGivenUpDoesNotStopTheNextOne(t *testing.T) {
	asked := make(chan struct{}, 1)
	given := false
	c := keyThenEcho(func(r *http.Request) error {
		if given {
			return nil
		}
		given = true
		asked <- struct{}{}
		<-r.Context().Done()
		return r.Context().Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-asked; cancel() }()
	if _, err := c.TranslateText(ctx, "auto", "it", "hello"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a translation given up ended with %v, want context.Canceled", err)
	}

	result, err := c.TranslateText(t.Context(), "auto", "it", "hello")
	if err != nil || result.Text != "hello" {
		t.Fatalf("the next translation = %q, %v", result.Text, err)
	}
}

func TestAMissingKeyIsNotAskedAgainAtOnce(t *testing.T) {
	fetches := 0
	c := keyThenEcho(func(*http.Request) error {
		fetches++
		if fetches == 1 {
			return errors.New("no route")
		}
		return nil
	})
	for range 2 {
		if _, err := c.TranslateText(t.Context(), "auto", "it", "hello"); err == nil {
			t.Fatal("translated without a key")
		}
	}
	if fetches != 1 {
		t.Fatalf("asked for the key %d times in a row, want 1", fetches)
	}

	c.keyMissAt = time.Now().Add(-time.Minute)
	if _, err := c.TranslateText(t.Context(), "auto", "it", "hello"); err != nil {
		t.Fatalf("a minute later: %v", err)
	}
}
