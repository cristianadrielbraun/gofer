package avatar

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

// emptyImageResolver answers every path with an empty image, except those in
// images. TXT lookups name the logo at logoURL.
func emptyImageResolver(logoURL string, images map[string]string) *Resolver {
	r := NewResolver()
	r.lookupIPAddr = publicLookupIPAddr
	r.lookupTXT = func(context.Context, string) ([]string, error) {
		if logoURL == "" {
			return nil, &net.DNSError{IsNotFound: true}
		}
		return []string{"v=BIMI1; l=" + logoURL}, nil
	}
	r.client = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		contentType := "image/x-icon"
		if strings.HasSuffix(req.URL.Path, ".svg") {
			contentType = "image/svg+xml"
		}
		if req.URL.Path == "/" {
			return nil, errors.New("no homepage")
		}
		return &http.Response{
			StatusCode: http.StatusOK, Request: req, Header: http.Header{"Content-Type": {contentType}},
			Body: io.NopCloser(strings.NewReader(images[req.URL.Path])),
		}, nil
	})}
	return r
}

func TestEmptyImageIsNoImage(t *testing.T) {
	const email = "person@brand.example"
	r := emptyImageResolver("https://brand.example/logo.svg", nil)
	for name, resolve := range map[string]func() (Image, bool, error){
		"gravatar": func() (Image, bool, error) { return r.fetchGravatar(t.Context(), GravatarHash(email)) },
		"bimi":     func() (Image, bool, error) { return r.fetchBIMI(t.Context(), "brand.example") },
		"domain icon": func() (Image, bool, error) {
			return r.fetchRemoteAvatarImage(t.Context(), "domain_icon", "https://brand.example/favicon.ico")
		},
		"svg icon": func() (Image, bool, error) {
			return r.fetchRemoteAvatarImage(t.Context(), "domain_icon", "https://brand.example/favicon.svg")
		},
	} {
		if image, found, err := resolve(); found || err != nil {
			t.Errorf("%s: empty answer = %+v, %v, %v, want no image and no error", name, image, found, err)
		}
	}
}

func TestDomainIconGoesPastAnEmptyOne(t *testing.T) {
	r := emptyImageResolver("", map[string]string{"/favicon.png": "png"})
	image, found, err := r.ResolveDomainIcon(t.Context(), "person@brand.example")
	if err != nil || !found || image.SourceURL != "https://brand.example/favicon.png" || string(image.Data) != "png" {
		t.Fatalf("ResolveDomainIcon() = %+v, %v, %v, want the first icon that has an image", image, found, err)
	}
}
