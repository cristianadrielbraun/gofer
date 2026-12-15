package views

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestClassesUseTheImportantSuffix keeps Tailwind's important marker at the
// end of a class (max-lg:h-dvh!), never in front (max-lg:!h-dvh). v2's
// components merge their classes with TwMerge, which rewrites the front
// form to the end form, while Tailwind builds its CSS from these files: a
// class written with the marker in front gets no CSS once a component
// merged it, as the compose dialog's panel did.
func TestClassesUseTheImportantSuffix(t *testing.T) {
	literal := regexp.MustCompile("\"[^\"\\n]*\"|`[^`]*`")
	frontMarker := regexp.MustCompile(`^(?:[^\s!]*:)?![a-z\[-]`)
	var files []string
	for _, pattern := range []string{"*.templ", "*.go", "../../components/*/*.templ", "../../components/*/*.go"} {
		found, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_templ.go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, text := range literal.FindAllString(string(source), -1) {
			for _, class := range strings.Fields(strings.Trim(text, "\"`")) {
				if frontMarker.MatchString(class) && !strings.HasPrefix(class, "!=") {
					t.Errorf("%s: %q has the important marker in front; write it at the end", file, class)
				}
			}
		}
	}
}
